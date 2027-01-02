package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// platformSkillsRetiredColumns are the names SF-02 retired when it removed the
// builtin_strategy double track.
var platformSkillsRetiredColumns = []string{"driver_mode", "strategy_id"}

// TestPlatformSkillsDriverColumnsHaveNoRuntimeSQL pins the two retired
// platform_skills columns (driver_mode, strategy_id): after single-engine
// MongoDB convergence retired the legacy SQLite DDL as well, zero production
// string literals in internal/server may reference either column name.
func TestPlatformSkillsDriverColumnsHaveNoRuntimeSQL(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the package directory")
	}
	dir := filepath.Dir(self)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("cannot list %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	scanned := 0
	var failures []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("cannot parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(file, func(node ast.Node) bool {
			literal, isLiteral := node.(*ast.BasicLit)
			if !isLiteral || literal.Kind != token.STRING {
				return true
			}
			value := literal.Value
			named := platformSkillsColumnsIn(value)
			if len(named) == 0 {
				return true
			}
			for _, column := range named {
				offset := strings.Index(value, column)
				line := fset.Position(literal.Pos()).Line + strings.Count(value[:offset], "\n")
				location := name + ":" + strconv.Itoa(line)
				failures = append(failures, location+" still names retired "+column+": "+statementHead(strings.Trim(value, "\"\u0060")))
			}
			return true
		})
	}
	sort.Strings(failures)
	if len(failures) != 0 {
		t.Fatalf("platform_skills.driver_mode / strategy_id are retired from production code (SF-02):\n  %s", strings.Join(failures, "\n  "))
	}
	if scanned <= 100 {
		t.Fatalf("only %d non-test Go files were scanned in %s; the guard is not covering the package", scanned, dir)
	}
}

func platformSkillsColumnsIn(literal string) []string {
	var found []string
	for _, column := range platformSkillsRetiredColumns {
		if strings.Contains(literal, column) {
			found = append(found, column)
		}
	}
	return found
}
