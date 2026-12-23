package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// deadSymbolsRemovedByINT78 lists identifiers that had no production caller and
// were removed from this package (INT-78, dead-code shelf of the 11-22 ledger).
// A production reference coming back is either a resurrected dead path or a
// deliberate revival - either way it must not arrive silently, so the guard
// fails and names the file and line.
//
// test-only helpers that were moved into _test.go files keep their names; this
// guard only reads production sources, so those stay legal by construction.
var deadSymbolsRemovedByINT78 = []string{
	"gatewayMySQLDuplicateKey",
	"knowledgeBaseCapabilityCompatible",
	"TouchContext",
	"TouchAgentContext",
	"tokenIssuedVia",
	"clientCapabilities",
	"runK8SMCPStdioContext",
	"Stalled",
	"LiveCount",
	"shouldCloseWrite",
	"decodeEdgeClosePayload",
	"isResidualProcessesTerminated",
	"parseCOSSecret",
	"hasUnresolvedMutation",
}

func TestRemovedDeadSymbolsStayOutOfProductionSources(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the guard source file")
	}
	dir := filepath.Dir(self)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	dead := make(map[string]bool, len(deadSymbolsRemovedByINT78))
	for _, name := range deadSymbolsRemovedByINT78 {
		dead[name] = true
	}
	scanned := 0
	var findings []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(parsed, func(node ast.Node) bool {
			ident, isIdent := node.(*ast.Ident)
			if !isIdent || !dead[ident.Name] {
				return true
			}
			position := fset.Position(ident.Pos())
			findings = append(findings, name+":"+strconv.Itoa(position.Line)+" "+ident.Name)
			return true
		})
	}
	if scanned <= 100 {
		t.Fatalf("scanned only %d production files; the walk is broken and would pass vacuously", scanned)
	}
	if len(findings) > 0 {
		t.Fatalf("production sources name symbols removed by INT-78 (dead code came back):\n  %s", strings.Join(findings, "\n  "))
	}
}

// deadSymbolsRemovedByArchBatch1 lists identifiers and tool-name literals removed
// by architecture governance batch 1 (zero production callers re-verified with
// grep before removal). Their return must be a deliberate, reviewed revival.
var (
	deadSymbolsRemovedByArchBatch1 = []string{
		"runSSHHostInspect",
		"handleToolSSHInspect",
		"SSHInspectReport",
		"sshInspectOptions",
		"AcquireConn",
		"RedialConn",
		"legacySkillCatalogInputs",
		// Batch 2 retired dual-track collectors, runner bypasses, and Tier C writers:
		"collectAgentVMMetricsJSON",
		"collectAgentContainerMetricsJSON",
		"collectAgentAppMetricsJSON",
		"bridgeNativeMonitorCollectToSnapshots",
		"bridgeMongoNativeMonitorCollectToSnapshots",
		"buildImageDiscoveryDirectCommand",
		"storeMachineLogin",
		"storeMongoMachineLogin",
		"planMachineLoginBatch",
		"importMachineLoginBatch",
		"resolveMachineLogin",
		"machineLoginAAD",
		"machineLoginMAC",
		"HandleMachineDiagnostics",
		"ReadMachineDiagnostic",
		// Batch 3 zombie cleanup & File-Library-only convergence:
		"gatewayAuditStorageMode",
		"HandleRetiredInboundWS",
		"newKnowledgeBaseHTTPHandler",
		"recallKnowledgeBaseForMonitorRun",
		"searchControlPlaneKnowledgeItems",
		"finishProxyAudit",
		"runDoSQLStatement",
		"webMCPToolDefinition",
		"k8sMCPToolDefinition",
		"marshalModelProviderStatus",
		"normalizeSensitiveFilter",
		"resolveWebhookHost",
		"containsWebString",
	}
	deadToolLiteralsRemovedByArchBatch1 = []string{
		"doops_ssh_inspect",
		"app_metrics_internal_only",
	}
)

func TestArchBatch1RemovedDeadCodeStaysOut(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the guard source file")
	}
	dir := filepath.Dir(self)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	deadIdents := map[string]bool{}
	for _, name := range deadSymbolsRemovedByArchBatch1 {
		deadIdents[name] = true
	}
	deadLiterals := map[string]bool{}
	for _, name := range deadToolLiteralsRemovedByArchBatch1 {
		deadLiterals[name] = true
	}
	scanned := 0
	var findings []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(parsed, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.Ident:
				if deadIdents[n.Name] {
					findings = append(findings, name+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+" "+n.Name)
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if v, err := strconv.Unquote(n.Value); err == nil && deadLiterals[v] {
						findings = append(findings, name+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+" "+n.Value)
					}
				}
			}
			return true
		})
	}
	if scanned <= 100 {
		t.Fatalf("scanned only %d production files; the walk is broken and would pass vacuously", scanned)
	}
	if len(findings) > 0 {
		t.Fatalf("production sources name code removed by architecture batch 1:\n  %s", strings.Join(findings, "\n  "))
	}
}
