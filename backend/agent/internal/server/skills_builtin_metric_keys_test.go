package server

import (
	"io/fs"
	"path"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// builtinPluginDeclaredMetricKeys collects every metric key a builtin plugin.yaml
// asks the console to chart or summarize: trend_series.metric_keys,
// kpi_grid.items[].key and home_widget.metrics[].key.
func builtinPluginDeclaredMetricKeys(t *testing.T, raw []byte) map[string][]string {
	t.Helper()
	var doc struct {
		UI struct {
			Slots struct {
				HomeWidget struct {
					Metrics []struct {
						Key string `yaml:"key"`
					} `yaml:"metrics"`
				} `yaml:"home_widget"`
			} `yaml:"slots"`
			Views []struct {
				Type       string   `yaml:"type"`
				MetricKeys []string `yaml:"metric_keys"`
				Items      []struct {
					Key string `yaml:"key"`
				} `yaml:"items"`
			} `yaml:"views"`
		} `yaml:"ui"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode plugin.yaml: %v", err)
	}
	declared := map[string][]string{}
	for _, metric := range doc.UI.Slots.HomeWidget.Metrics {
		if metric.Key != "" {
			declared["home_widget"] = append(declared["home_widget"], metric.Key)
		}
	}
	for _, view := range doc.UI.Views {
		switch view.Type {
		case "trend_series":
			declared["trend_series"] = append(declared["trend_series"], view.MetricKeys...)
		case "kpi_grid":
			for _, item := range view.Items {
				if item.Key != "" {
					declared["kpi_grid"] = append(declared["kpi_grid"], item.Key)
				}
			}
		}
	}
	return declared
}

func builtinSkillScriptText(t *testing.T, slug string) string {
	t.Helper()
	root := path.Join("skills_builtin", slug, "scripts")
	var text strings.Builder
	err := fs.WalkDir(builtinSkillPackagesFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		body, readErr := fs.ReadFile(builtinSkillPackagesFS, p)
		if readErr != nil {
			return readErr
		}
		text.Write(body)
		text.WriteByte('\n')
		return nil
	})
	if err != nil {
		return ""
	}
	return text.String()
}

// TestBuiltinPluginMetricKeysAreEmittedByTheirScripts locks the contract between
// a builtin plugin.yaml and its inspection script. A key the console charts but
// the script never emits renders as an empty trend with no error anywhere, which
// is how inspect-k8s-cluster lost its trend charts when its script moved to short
// metric keys while trend_series kept the old long names.
func TestBuiltinPluginMetricKeysAreEmittedByTheirScripts(t *testing.T) {
	entries, err := fs.ReadDir(builtinSkillPackagesFS, "skills_builtin")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		slug := entry.Name()
		raw, err := fs.ReadFile(builtinSkillPackagesFS, path.Join("skills_builtin", slug, "plugin.yaml"))
		if err != nil {
			continue
		}
		scripts := builtinSkillScriptText(t, slug)
		if scripts == "" {
			continue
		}
		declared := builtinPluginDeclaredMetricKeys(t, raw)
		kinds := make([]string, 0, len(declared))
		for kind := range declared {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		for _, kind := range kinds {
			for _, key := range declared[kind] {
				checked++
				if !strings.Contains(scripts, key) {
					t.Errorf("%s: plugin.yaml %s declares metric key %q but scripts/ never emits it", slug, kind, key)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no builtin plugin metric keys were checked; the contract test is not exercising anything")
	}
}

func TestBuiltinPluginResourceTableKeysMatchScripts(t *testing.T) {
	entries, err := fs.ReadDir(builtinSkillPackagesFS, "skills_builtin")
	if err != nil {
		t.Fatal(err)
	}
	checkedTables := 0
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") {
			continue
		}
		slug := entry.Name()
		raw, err := fs.ReadFile(builtinSkillPackagesFS, path.Join("skills_builtin", slug, "plugin.yaml"))
		if err != nil {
			continue
		}
		scripts := builtinSkillScriptText(t, slug)
		if scripts == "" {
			continue
		}
		var doc struct {
			UI struct {
				Views []struct {
					Type      string `yaml:"type"`
					SourceKey string `yaml:"source_key"`
					Columns   []struct {
						Key string `yaml:"key"`
					} `yaml:"columns"`
				} `yaml:"views"`
			} `yaml:"ui"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: decode plugin.yaml: %v", slug, err)
		}
		for _, view := range doc.UI.Views {
			if view.Type != "resource_table" {
				continue
			}
			checkedTables++
			if view.SourceKey != "" && !strings.Contains(scripts, view.SourceKey) {
				t.Errorf("%s: resource_table source_key %q missing in scripts/", slug, view.SourceKey)
			}
			for _, col := range view.Columns {
				if col.Key != "" && !strings.Contains(scripts, col.Key) {
					t.Errorf("%s: resource_table(%s) column key %q missing in scripts/", slug, view.SourceKey, col.Key)
				}
			}
			if slug == "inspect-k8s-cluster" && view.SourceKey == "namespace_usage" {
				colSet := make(map[string]bool, len(view.Columns))
				for _, col := range view.Columns {
					colSet[col.Key] = true
				}
				if !colSet["pod_count"] || !colSet["abnormal_pod_count"] || colSet["pod_bad"] {
					t.Errorf("inspect-k8s-cluster namespace_usage columns invalid: %+v", view.Columns)
				}
			}
		}
	}
	if checkedTables == 0 {
		t.Fatal("no builtin resource_table views were checked")
	}
}
