package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	monitorScheduleAPIVersion   = "doops.sh/v1alpha1"
	monitorScheduleKind         = "MonitorSchedule"
	maxMonitorScheduleYAMLBytes = 1 << 20 // 1 MiB per file
)

var (
	cliScheduleIDPattern           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	cliScheduleStdin     io.Reader = os.Stdin
)

type cliMonitorTargetRef struct {
	Cluster  string `json:"cluster" yaml:"cluster"`
	Instance string `json:"instance" yaml:"instance"`
}

func (t *cliMonitorTargetRef) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		raw := strings.TrimSpace(value.Value)
		cluster, instance, ok := strings.Cut(raw, "/")
		cluster = strings.TrimSpace(cluster)
		instance = strings.TrimSpace(instance)
		if !ok || cluster == "" || instance == "" || strings.Contains(instance, "/") {
			return fmt.Errorf("invalid target %q (expected cluster/instance)", raw)
		}
		t.Cluster = cluster
		t.Instance = instance
		return nil
	case yaml.MappingNode:
		type rawTarget struct {
			Cluster  string `yaml:"cluster"`
			Instance string `yaml:"instance"`
		}
		var rt rawTarget
		if err := value.Decode(&rt); err != nil {
			return err
		}
		rt.Cluster = strings.TrimSpace(rt.Cluster)
		rt.Instance = strings.TrimSpace(rt.Instance)
		if rt.Cluster == "" || rt.Instance == "" {
			return fmt.Errorf("target mapping requires non-empty cluster and instance")
		}
		t.Cluster = rt.Cluster
		t.Instance = rt.Instance
		return nil
	default:
		return fmt.Errorf("target must be a cluster/instance string or {cluster, instance} object")
	}
}

func (t cliMonitorTargetRef) MarshalYAML() (any, error) {
	return strings.TrimSpace(t.Cluster) + "/" + strings.TrimSpace(t.Instance), nil
}

type monitorScheduleYAMLDoc struct {
	APIVersion string                      `yaml:"apiVersion"`
	Kind       string                      `yaml:"kind"`
	Metadata   monitorScheduleYAMLMetadata `yaml:"metadata"`
	Spec       monitorScheduleYAMLSpec     `yaml:"spec"`
}

type monitorScheduleYAMLMetadata struct {
	ID          string `yaml:"id,omitempty"`
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
}

type monitorScheduleYAMLScope struct {
	Mode       string                `yaml:"mode,omitempty"`
	Targets    []cliMonitorTargetRef `yaml:"targets,omitempty"`
	Tags       []string              `yaml:"tags,omitempty"`
	MachineIDs []string              `yaml:"machine_ids,omitempty"`
}

type monitorScheduleYAMLSpec struct {
	Enabled         *bool                    `yaml:"enabled,omitempty"`
	Interval        string                   `yaml:"interval,omitempty"`
	IntervalSeconds int                      `yaml:"interval_seconds,omitempty"`
	Scope           monitorScheduleYAMLScope `yaml:"scope,omitempty"`
	Skills          []string                 `yaml:"skills,omitempty"`
	Prompt          string                   `yaml:"prompt,omitempty"`
	Command         string                   `yaml:"command,omitempty"`
	Inputs          map[string]any           `yaml:"inputs,omitempty"`
	Thresholds      map[string]any           `yaml:"thresholds,omitempty"`
}

type normalizedScheduleSpec struct {
	Source          string
	ID              string
	Name            string
	Description     string
	Enabled         bool
	IntervalSeconds int
	ScopeMode       string
	Targets         []cliMonitorTargetRef
	Tags            []string
	MachineIDs      []string
	Skills          []string
	Prompt          string
	Command         string
	Inputs          map[string]any
	Thresholds      map[string]any
}

func parseScheduleInterval(intervalStr string, intervalSec int) (int, error) {
	raw := strings.TrimSpace(intervalStr)
	var parsedSec int
	if raw != "" {
		sec, err := parseDurationSeconds(raw)
		if err != nil {
			return 0, fmt.Errorf("invalid spec.interval %q: %w", raw, err)
		}
		parsedSec = sec
	}
	if parsedSec > 0 && intervalSec > 0 && parsedSec != intervalSec {
		return 0, fmt.Errorf("spec.interval (%ds) conflicts with spec.interval_seconds (%ds)", parsedSec, intervalSec)
	}
	sec := parsedSec
	if sec == 0 {
		sec = intervalSec
	}
	if sec == 0 {
		sec = 300
	}
	if sec < 60 || sec > 7*86400 {
		return 0, fmt.Errorf("schedule interval %ds out of range (must be 60s..7d)", sec)
	}
	return sec, nil
}

func parseDurationSeconds(raw string) (int, error) {
	if strings.HasSuffix(raw, "d") && !strings.ContainsAny(raw[:len(raw)-1], "hms") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("expected positive day count like 1d or 7d")
		}
		return days * 86400, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 || d%time.Second != 0 {
		return 0, fmt.Errorf("must be a positive whole number of seconds (e.g. 15m, 1h, 24h, 300s)")
	}
	return int(d / time.Second), nil
}

func formatScheduleInterval(sec int) string {
	switch {
	case sec <= 0:
		return "5m"
	case sec%3600 == 0:
		return fmt.Sprintf("%dh", sec/3600)
	case sec%60 == 0:
		return fmt.Sprintf("%dm", sec/60)
	default:
		return fmt.Sprintf("%ds", sec)
	}
}

func decodeMonitorScheduleYAMLStream(source string, data []byte) ([]normalizedScheduleSpec, error) {
	if len(data) > maxMonitorScheduleYAMLBytes {
		return nil, fmt.Errorf("%s exceeds %d byte limit", source, maxMonitorScheduleYAMLBytes)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var out []normalizedScheduleSpec
	docIndex := 0
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s (document #%d): %w", source, docIndex+1, err)
		}
		docIndex++
		// Skip empty or comment-only YAML documents (e.g. trailing ---).
		if node.Kind == 0 || (node.Kind == yaml.DocumentNode && (len(node.Content) == 0 || node.Content[0].Tag == "!!null")) {
			continue
		}
		var rawBuf bytes.Buffer
		enc := yaml.NewEncoder(&rawBuf)
		if err := enc.Encode(&node); err != nil {
			return nil, fmt.Errorf("%s (document #%d): %w", source, docIndex, err)
		}
		_ = enc.Close()

		var doc monitorScheduleYAMLDoc
		strictDec := yaml.NewDecoder(bytes.NewReader(rawBuf.Bytes()))
		strictDec.KnownFields(true)
		if err := strictDec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("%s (document #%d): %w", source, docIndex, err)
		}
		spec, err := normalizeMonitorScheduleYAMLDoc(fmt.Sprintf("%s#%d", source, docIndex), doc)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

func normalizeMonitorScheduleYAMLDoc(source string, doc monitorScheduleYAMLDoc) (normalizedScheduleSpec, error) {
	if strings.TrimSpace(doc.APIVersion) != monitorScheduleAPIVersion {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: unsupported apiVersion %q (want %q)", source, doc.APIVersion, monitorScheduleAPIVersion)
	}
	if strings.TrimSpace(doc.Kind) != monitorScheduleKind {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: unsupported kind %q (want %q)", source, doc.Kind, monitorScheduleKind)
	}
	id := strings.TrimSpace(doc.Metadata.ID)
	if id != "" && !cliScheduleIDPattern.MatchString(id) {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: invalid metadata.id %q (must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$)", source, id)
	}
	name := strings.TrimSpace(doc.Metadata.Name)
	if name == "" || len(name) > 128 {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: metadata.name is required (1-128 bytes)", source)
	}
	desc := strings.TrimSpace(doc.Metadata.Description)
	if len(desc) > 256 {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: metadata.description exceeds 256 bytes", source)
	}
	enabled := true
	if doc.Spec.Enabled != nil {
		enabled = *doc.Spec.Enabled
	}
	intervalSec, err := parseScheduleInterval(doc.Spec.Interval, doc.Spec.IntervalSeconds)
	if err != nil {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: %w", source, err)
	}
	mode := strings.TrimSpace(doc.Spec.Scope.Mode)
	if mode == "" {
		switch {
		case len(doc.Spec.Scope.MachineIDs) > 0:
			mode = "ssh_machines"
		case len(doc.Spec.Scope.Targets) > 0:
			mode = "targets"
		case len(doc.Spec.Scope.Tags) > 0:
			mode = "tags"
		default:
			mode = "all_online"
		}
	}
	switch mode {
	case "all_online", "targets", "tags", "ssh_machines":
	default:
		return normalizedScheduleSpec{}, fmt.Errorf("%s: invalid spec.scope.mode %q (want all_online|targets|tags|ssh_machines)", source, mode)
	}
	if mode == "targets" && len(doc.Spec.Scope.Targets) == 0 {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: spec.scope.targets is required when scope.mode=targets", source)
	}
	if mode == "tags" && len(doc.Spec.Scope.Tags) == 0 {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: spec.scope.tags is required when scope.mode=tags", source)
	}
	skills := make([]string, 0, len(doc.Spec.Skills))
	seenSkill := map[string]bool{}
	for _, raw := range doc.Spec.Skills {
		slug := strings.ToLower(strings.TrimSpace(raw))
		if slug == "" || seenSkill[slug] {
			continue
		}
		seenSkill[slug] = true
		skills = append(skills, slug)
	}
	if len(doc.Spec.Inputs) > 0 && len(skills) != 1 {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: spec.inputs requires exactly 1 skill in spec.skills", source)
	}
	prompt := strings.TrimSpace(doc.Spec.Prompt)
	command := strings.TrimSpace(doc.Spec.Command)
	if len(skills) == 0 && prompt == "" && command == "" {
		return normalizedScheduleSpec{}, fmt.Errorf("%s: at least one of spec.skills, spec.prompt, or spec.command is required", source)
	}

	tags := cleanStringList(doc.Spec.Scope.Tags)
	machineIDs := cleanStringList(doc.Spec.Scope.MachineIDs)
	targets := append([]cliMonitorTargetRef(nil), doc.Spec.Scope.Targets...)
	if targets == nil {
		targets = []cliMonitorTargetRef{}
	}

	return normalizedScheduleSpec{
		Source:          source,
		ID:              id,
		Name:            name,
		Description:     desc,
		Enabled:         enabled,
		IntervalSeconds: intervalSec,
		ScopeMode:       mode,
		Targets:         targets,
		Tags:            tags,
		MachineIDs:      machineIDs,
		Skills:          skills,
		Prompt:          prompt,
		Command:         command,
		Inputs:          normalizeJSONMap(doc.Spec.Inputs),
		Thresholds:      normalizeJSONMap(doc.Spec.Thresholds),
	}, nil
}

func cleanStringList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func normalizeJSONMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return in
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return in
	}
	return out
}

func loadMonitorScheduleYAMLFiles(paths []string) ([]normalizedScheduleSpec, error) {
	var all []normalizedScheduleSpec
	seenID := map[string]string{}
	seenAnonName := map[string]string{}

	addSpecs := func(specs []normalizedScheduleSpec) error {
		for _, s := range specs {
			if s.ID != "" {
				if prev, dup := seenID[s.ID]; dup {
					return fmt.Errorf("duplicate metadata.id %q in %s and %s", s.ID, prev, s.Source)
				}
				seenID[s.ID] = s.Source
			} else {
				if prev, dup := seenAnonName[s.Name]; dup {
					return fmt.Errorf("duplicate metadata.name %q without metadata.id in %s and %s", s.Name, prev, s.Source)
				}
				seenAnonName[s.Name] = s.Source
			}
			all = append(all, s)
		}
		return nil
	}

	for _, rawPath := range paths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		if p == "-" {
			data, err := io.ReadAll(io.LimitReader(cliScheduleStdin, maxMonitorScheduleYAMLBytes+1))
			if err != nil {
				return nil, fmt.Errorf("read stdin: %w", err)
			}
			specs, err := decodeMonitorScheduleYAMLStream("stdin", data)
			if err != nil {
				return nil, err
			}
			if err := addSpecs(specs); err != nil {
				return nil, err
			}
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		if info.IsDir() {
			entries, err := os.ReadDir(p)
			if err != nil {
				return nil, fmt.Errorf("read dir %s: %w", p, err)
			}
			var filePaths []string
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext == ".yaml" || ext == ".yml" {
					filePaths = append(filePaths, filepath.Join(p, e.Name()))
				}
			}
			sort.Strings(filePaths)
			if len(filePaths) == 0 {
				return nil, fmt.Errorf("directory %s contains no .yaml/.yml files", p)
			}
			for _, fp := range filePaths {
				data, err := os.ReadFile(fp)
				if err != nil {
					return nil, fmt.Errorf("read %s: %w", fp, err)
				}
				specs, err := decodeMonitorScheduleYAMLStream(fp, data)
				if err != nil {
					return nil, err
				}
				if err := addSpecs(specs); err != nil {
					return nil, err
				}
			}
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		specs, err := decodeMonitorScheduleYAMLStream(p, data)
		if err != nil {
			return nil, err
		}
		if err := addSpecs(specs); err != nil {
			return nil, err
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no MonitorSchedule documents found in input")
	}
	return all, nil
}

func scheduleDiffFields(existing cliMonitorSchedule, want normalizedScheduleSpec, defaults map[string]any) []string {
	var changes []string
	if strings.TrimSpace(existing.Name) != want.Name {
		changes = append(changes, "name")
	}
	if strings.TrimSpace(existing.Description) != want.Description {
		changes = append(changes, "description")
	}
	if existing.Enabled != want.Enabled {
		changes = append(changes, "enabled")
	}
	if existing.IntervalSeconds != want.IntervalSeconds {
		changes = append(changes, "interval")
	}
	if strings.TrimSpace(existing.ScopeMode) != want.ScopeMode {
		changes = append(changes, "scope.mode")
	}
	if !equalTargetRefs(existing.Targets, want.Targets) {
		changes = append(changes, "scope.targets")
	}
	if !equalStringSlices(existing.Tags, want.Tags) {
		changes = append(changes, "scope.tags")
	}
	if !equalStringSlices(existing.MachineIDs, want.MachineIDs) {
		changes = append(changes, "scope.machine_ids")
	}
	if !equalStringSlices(existing.Skills, want.Skills) {
		changes = append(changes, "skills")
	}
	if strings.TrimSpace(existing.Prompt) != want.Prompt {
		changes = append(changes, "prompt")
	}
	if strings.TrimSpace(existing.Command) != want.Command {
		changes = append(changes, "command")
	}
	if !equalJSONMaps(existing.Inputs, want.Inputs) {
		changes = append(changes, "inputs")
	}
	wantThresholds := mergeThresholdDefaults(defaults, want.Thresholds)
	curThresholds := mergeThresholdDefaults(defaults, existing.Thresholds)
	if len(wantThresholds) > 0 && !equalJSONMaps(curThresholds, wantThresholds) {
		changes = append(changes, "thresholds")
	}
	return changes
}

func mergeThresholdDefaults(defaults, overrides map[string]any) map[string]any {
	if len(defaults) == 0 && len(overrides) == 0 {
		return nil
	}
	merged := make(map[string]any, len(defaults)+len(overrides))
	for k, v := range defaults {
		merged[k] = v
	}
	for k, v := range overrides {
		merged[k] = v
	}
	return normalizeJSONMap(merged)
}

func equalTargetRefs(a, b []cliMonitorTargetRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i].Cluster) != strings.TrimSpace(b[i].Cluster) ||
			strings.TrimSpace(a[i].Instance) != strings.TrimSpace(b[i].Instance) {
			return false
		}
	}
	return true
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalJSONMaps(a, b map[string]any) bool {
	na := normalizeJSONMap(a)
	nb := normalizeJSONMap(b)
	if len(na) == 0 && len(nb) == 0 {
		return true
	}
	return reflect.DeepEqual(na, nb)
}

func buildScheduleMutationPayload(action, id string, spec normalizedScheduleSpec) map[string]any {
	body := map[string]any{
		"action":           action,
		"name":             spec.Name,
		"description":      spec.Description,
		"enabled":          spec.Enabled,
		"scope_mode":       spec.ScopeMode,
		"targets":          spec.Targets,
		"tags":             spec.Tags,
		"skills":           spec.Skills,
		"interval_seconds": spec.IntervalSeconds,
	}
	if id != "" {
		body["id"] = id
	}
	if len(spec.MachineIDs) > 0 {
		body["machine_ids"] = spec.MachineIDs
	}
	if spec.Prompt != "" {
		body["prompt"] = spec.Prompt
	}
	if spec.Command != "" {
		body["command"] = spec.Command
	}
	if len(spec.Inputs) > 0 {
		body["inputs"] = spec.Inputs
	}
	if len(spec.Thresholds) > 0 {
		body["thresholds"] = spec.Thresholds
	}
	return body
}

func runMonitorScheduleApply(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor schedule apply", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var files stringListFlag
	f.Var(&files, "f", "YAML file, directory, or '-' for stdin (repeatable)")
	f.Var(&files, "file", "Alias for -f")
	dryRun := f.Bool("dry-run", false, "Preview create/update/unchanged plan without writing")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if len(files) == 0 {
		return fmt.Errorf("-f <file|dir|-> is required")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	specs, err := loadMonitorScheduleYAMLFiles(files)
	if err != nil {
		return err
	}
	existingList, rawResp, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return err
	}
	defaults, _ := rawResp["defaults"].(map[string]any)

	byID := make(map[string]cliMonitorSchedule, len(existingList))
	byName := make(map[string][]cliMonitorSchedule, len(existingList))
	for _, s := range existingList {
		byID[s.ID] = s
		byName[s.Name] = append(byName[s.Name], s)
	}

	type applyPlanItem struct {
		Spec     normalizedScheduleSpec
		Op       string // create | update | unchanged
		TargetID string
		Changes  []string
	}
	plan := make([]applyPlanItem, 0, len(specs))
	createCount, updateCount, unchangedCount := 0, 0, 0

	for _, spec := range specs {
		var (
			matched cliMonitorSchedule
			found   bool
		)
		if spec.ID != "" {
			matched, found = byID[spec.ID]
		} else {
			candidates := byName[spec.Name]
			if len(candidates) > 1 {
				ids := make([]string, 0, len(candidates))
				for _, c := range candidates {
					ids = append(ids, c.ID)
				}
				return fmt.Errorf("ambiguous_schedule_name: %d existing schedules match name %q (%s); set metadata.id in %s", len(candidates), spec.Name, strings.Join(ids, ", "), spec.Source)
			}
			if len(candidates) == 1 {
				matched = candidates[0]
				found = true
			}
		}
		if !found {
			createCount++
			plan = append(plan, applyPlanItem{Spec: spec, Op: "create", TargetID: spec.ID})
			continue
		}
		changes := scheduleDiffFields(matched, spec, defaults)
		if len(changes) == 0 {
			unchangedCount++
			plan = append(plan, applyPlanItem{Spec: spec, Op: "unchanged", TargetID: matched.ID})
			continue
		}
		updateCount++
		plan = append(plan, applyPlanItem{Spec: spec, Op: "update", TargetID: matched.ID, Changes: changes})
	}

	if *dryRun {
		items := make([]map[string]any, 0, len(plan))
		for _, p := range plan {
			entry := map[string]any{
				"source": p.Spec.Source,
				"id":     p.TargetID,
				"name":   p.Spec.Name,
				"op":     p.Op,
			}
			if len(p.Changes) > 0 {
				entry["changes"] = p.Changes
			}
			items = append(items, entry)
		}
		return writeJSONOutput(out, map[string]any{
			"action":  "monitor.schedule.apply",
			"dry_run": true,
			"summary": map[string]int{
				"total":     len(plan),
				"create":    createCount,
				"update":    updateCount,
				"unchanged": unchangedCount,
			},
			"items": items,
		})
	}

	appliedIDs := make([]string, 0, len(plan))
	results := make([]map[string]any, 0, len(plan))
	for _, p := range plan {
		if p.Op == "unchanged" {
			results = append(results, map[string]any{
				"source": p.Spec.Source,
				"id":     p.TargetID,
				"name":   p.Spec.Name,
				"op":     "unchanged",
			})
			continue
		}
		payload := buildScheduleMutationPayload(p.Op, p.TargetID, p.Spec)
		rawReq, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		rawSave, err := gatewayControlPlaneRequest(http.MethodPost, gateway, token, "/v1/monitor/schedules", nil, rawReq)
		if err != nil {
			return fmt.Errorf("apply %s (%s %q): %w", p.Spec.Source, p.Op, p.Spec.Name, err)
		}
		var savedWrap struct {
			Schedule cliMonitorSchedule `json:"schedule"`
		}
		_ = json.Unmarshal(rawSave, &savedWrap)
		savedID := savedWrap.Schedule.ID
		if savedID == "" {
			savedID = p.TargetID
		}
		appliedIDs = append(appliedIDs, savedID)
		entry := map[string]any{
			"source": p.Spec.Source,
			"id":     savedID,
			"name":   p.Spec.Name,
			"op":     p.Op,
		}
		if len(p.Changes) > 0 {
			entry["changes"] = p.Changes
		}
		results = append(results, entry)
	}

	verified := true
	if len(appliedIDs) > 0 {
		afterList, _, err := fetchMonitorSchedules(gateway, token)
		if err != nil {
			return fmt.Errorf("applied %d schedule(s), but read-after-write verification failed: %w", len(appliedIDs), err)
		}
		afterByID := make(map[string]cliMonitorSchedule, len(afterList))
		for _, s := range afterList {
			afterByID[s.ID] = s
		}
		for _, id := range appliedIDs {
			if _, ok := afterByID[id]; !ok {
				return fmt.Errorf("schedule %q missing during read-after-write verification", id)
			}
		}
	}

	return writeJSONOutput(out, map[string]any{
		"action":   "monitor.schedule.apply",
		"dry_run":  false,
		"verified": verified,
		"summary": map[string]int{
			"total":     len(plan),
			"create":    createCount,
			"update":    updateCount,
			"unchanged": unchangedCount,
		},
		"items": results,
	})
}

func scheduleToYAMLDoc(s cliMonitorSchedule, defaults map[string]any) monitorScheduleYAMLDoc {
	enabled := s.Enabled
	scope := monitorScheduleYAMLScope{
		Mode: strings.TrimSpace(s.ScopeMode),
	}
	if len(s.Targets) > 0 {
		scope.Targets = s.Targets
	}
	if len(s.Tags) > 0 {
		scope.Tags = s.Tags
	}
	if len(s.MachineIDs) > 0 {
		scope.MachineIDs = s.MachineIDs
	}

	var thresholdOverrides map[string]any
	if len(s.Thresholds) > 0 {
		normCur := normalizeJSONMap(s.Thresholds)
		normDef := normalizeJSONMap(defaults)
		for k, v := range normCur {
			if len(normDef) == 0 || !reflect.DeepEqual(normDef[k], v) {
				if thresholdOverrides == nil {
					thresholdOverrides = map[string]any{}
				}
				thresholdOverrides[k] = v
			}
		}
	}

	return monitorScheduleYAMLDoc{
		APIVersion: monitorScheduleAPIVersion,
		Kind:       monitorScheduleKind,
		Metadata: monitorScheduleYAMLMetadata{
			ID:          s.ID,
			Name:        s.Name,
			Description: s.Description,
		},
		Spec: monitorScheduleYAMLSpec{
			Enabled:    &enabled,
			Interval:   formatScheduleInterval(s.IntervalSeconds),
			Scope:      scope,
			Skills:     s.Skills,
			Prompt:     s.Prompt,
			Command:    s.Command,
			Inputs:     s.Inputs,
			Thresholds: thresholdOverrides,
		},
	}
}

func runMonitorScheduleExport(args []string, servers []Server, configErr error, out io.Writer) error {
	f := flag.NewFlagSet("monitor schedule export", flag.ContinueOnError)
	f.SetOutput(out)
	target := f.String("target", "", "Configured route selecting the Gateway")
	var ids stringListFlag
	f.Var(&ids, "id", "Filter by schedule ID (repeatable)")
	skillFilter := f.String("skill", "", "Filter schedules that include this skill slug")
	outPath := f.String("out", "", "Write YAML to file instead of stdout")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	gateway, token, err := resolveCredentialGateway(*target, servers, configErr)
	if err != nil {
		return err
	}
	schedules, rawResp, err := fetchMonitorSchedules(gateway, token)
	if err != nil {
		return err
	}
	defaults, _ := rawResp["defaults"].(map[string]any)

	idSet := map[string]bool{}
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			idSet[trimmed] = true
		}
	}
	wantSkill := strings.ToLower(strings.TrimSpace(*skillFilter))

	filtered := make([]cliMonitorSchedule, 0, len(schedules))
	foundIDs := map[string]bool{}
	for _, s := range schedules {
		if len(idSet) > 0 {
			if !idSet[s.ID] {
				continue
			}
			foundIDs[s.ID] = true
		}
		if wantSkill != "" {
			has := false
			for _, sk := range s.Skills {
				if strings.ToLower(strings.TrimSpace(sk)) == wantSkill {
					has = true
					break
				}
			}
			if !has {
				continue
			}
		}
		filtered = append(filtered, s)
	}
	for id := range idSet {
		if !foundIDs[id] {
			return fmt.Errorf("schedule_not_found: schedule %q not found or not visible", id)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].ID < filtered[j].ID
	})

	var buf bytes.Buffer
	for i, s := range filtered {
		if i > 0 {
			buf.WriteString("---\n")
		}
		doc := scheduleToYAMLDoc(s, defaults)
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			return err
		}
		_ = enc.Close()
	}

	dest := strings.TrimSpace(*outPath)
	if dest != "" {
		if err := os.WriteFile(dest, buf.Bytes(), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dest, err)
		}
		return writeJSONOutput(out, map[string]any{
			"action": "monitor.schedule.export",
			"out":    dest,
			"count":  len(filtered),
		})
	}
	_, err = io.WriteString(out, buf.String())
	return err
}
