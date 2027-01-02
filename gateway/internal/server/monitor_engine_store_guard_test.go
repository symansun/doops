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

// TestMonitorStrategiesJSONHasNoRuntimeSQL pins task M-02 of the 11-22 security
// ledger (dead code / dead flag): SF-09 retired the native strategy selector,
// and single-engine MongoDB convergence retired the legacy SQL DDL as well, so
// zero production string literals in internal/server may name strategies_json.
func TestMonitorStrategiesJSONHasNoRuntimeSQL(t *testing.T) {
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
			if !strings.Contains(value, "strategies_json") {
				return true
			}
			line := fset.Position(literal.Pos()).Line + strings.Count(value[:strings.Index(value, "strategies_json")], "\n")
			location := name + ":" + strconv.Itoa(line)
			trimmed := strings.Trim(value, "\"\u0060")
			failures = append(failures, location+" still names retired strategies_json: "+statementHead(trimmed))
			return true
		})
	}
	sort.Strings(failures)
	if len(failures) != 0 {
		t.Fatalf("strategies_json is retired from production code (SF-09 / ledger M-02):\n  %s", strings.Join(failures, "\n  "))
	}
	if scanned <= 100 {
		t.Fatalf("only %d non-test Go files were scanned in %s; the guard is not covering the package", scanned, dir)
	}
}

// statementHead keeps the red output readable without dumping a whole statement body.
func statementHead(statement string) string {
	head := strings.Join(strings.Fields(statement), " ")
	if len(head) > 120 {
		head = head[:120] + "..."
	}
	return head
}
