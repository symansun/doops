package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// gatewayBakedDialectCalls lists the renderers whose output depends on the
// process dialect. A package-level var initialized from any of them is frozen
// at init time in the default (SQLite) spelling; a previous regression caused
// a MySQL Gateway to fail with
// "FUNCTION ... unixepoch does not exist".
var gatewayBakedDialectCalls = map[string]bool{
	"gatewayDialect":               true,
	"gatewayIdentifier":            true,
	"gatewayIdentifierFor":         true,
	"gatewayEpochNowSQL":           true,
	"gatewayEpochNowFor":           true,
	"gatewayEpochSecondsFor":       true,
	"gatewayConcatFor":             true,
	"gatewayNullSafeEqualsSQL":     true,
	"gatewayFilteredCountSQL":      true,
	"gatewayJSONEachValuesSQL":     true,
	"gatewayJSONEachKeysSQL":       true,
	"gatewayJSONObjectJoinSQL":     true,
	"gatewayJSONOrderedArraySQL":   true,
	"gatewayUpdateIgnoreSQL":       true,
	"gatewayUpsertSQL":             true,
	"gatewayUpsertBatchSQL":        true,
	"gatewayUpsertBatchSQLFor":     true,
	"gatewayExistingTableCountSQL": true,
	"gatewayListBaseTablesSQLFor":  true,
	"gatewayTableColumnsSQLFor":    true,
	"inventoryGrantsSQL":           true,
	"inventoryTokenFreshSQL":       true,
}

// gatewayVarScan is one package-level var whose initializer renders SQL for a
// dialect at init time.
type gatewayVarScan struct {
	file string
	line int
	name string
}

func gatewayDialectCallName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

// gatewayScanPackageVars returns every package-level var initializer that calls
// a dialect renderer, plus the total number of var specs it inspected. The
// count is the anti-vacuity check: a filter that silently skipped every file
// would otherwise look green.
func gatewayScanPackageVars(t *testing.T, dir string) ([]gatewayVarScan, int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	var hits []gatewayVarScan
	total := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				total++
				for _, expr := range value.Values {
					hit := false
					ast.Inspect(expr, func(node ast.Node) bool {
						call, ok := node.(*ast.CallExpr)
						if !ok {
							return true
						}
						if gatewayBakedDialectCalls[gatewayDialectCallName(call.Fun)] {
							hit = true
							return false
						}
						return true
					})
					if hit {
						for _, ident := range value.Names {
							hits = append(hits, gatewayVarScan{file: name, line: fset.Position(value.Pos()).Line, name: ident.Name})
						}
					}
				}
			}
		}
	}
	return hits, total
}

// TestGatewayMySQLNoDialectSQLBakedAtInit is the regression guard for the
// INT-28 defect: SQL rendered for a dialect must not be stored at package init.
func TestGatewayMySQLNoDialectSQLBakedAtInit(t *testing.T) {
	hits, total := gatewayScanPackageVars(t, ".")
	if total < 100 {
		// The package currently declares clearly more than a hundred package
		// level vars; a smaller count means the scan lost its files.
		t.Fatalf("scanned only %d package-level vars, want at least 100 (the scan is not looking at the package)", total)
	}
	for _, hit := range hits {
		t.Errorf("%s:%d: package-level var %s is initialized from dialect-rendered SQL; evaluate it per call instead, or a MySQL Gateway inherits the SQLite spelling", hit.file, hit.line, hit.name)
	}
	t.Logf("scanned %d package-level vars in internal/server, %d dialect-initialized", total, len(hits))
}

// TestGatewayBakedSQLGuardDetectsHistoricalDefect proves the guard is not a
// no-op: it must flag the exact initializer INT-28 removed.
func TestGatewayBakedSQLGuardDetectsHistoricalDefect(t *testing.T) {
	dir := t.TempDir()
	source := "package server\n\nvar inspectState = inspectionStateAt(gatewayEpochNowSQL())\nvar inspectReason = inspectionReasonAt(gatewayEpochNowSQL())\nvar harmless = 1 + 2\n"
	if err := os.WriteFile(filepath.Join(dir, "baked.go"), []byte(source), 0o644); err != nil {
		t.Fatalf("write guard fixture: %v", err)
	}
	hits, total := gatewayScanPackageVars(t, dir)
	if total != 3 {
		t.Fatalf("guard fixture var count = %d, want 3", total)
	}
	var names []string
	for _, hit := range hits {
		names = append(names, hit.name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "inspectReason,inspectState" {
		t.Fatalf("guard flagged %v, want inspectReason and inspectState", names)
	}
	if hits[0].file != "baked.go" {
		t.Fatalf("guard attributed the defect to %s, want baked.go", hits[0].file)
	}
}
