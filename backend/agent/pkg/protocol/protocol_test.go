package protocol

import (
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProtocolPackageZeroControlPlaneImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read protocol dir: %v", err)
	}
	fset := token.NewFileSet()
	prodFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		prodFiles++
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			pkg := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(pkg, "/internal/") ||
				strings.Contains(pkg, "mongo-driver") ||
				pkg == "database/sql" ||
				pkg == "net/http" {
				t.Errorf("%s imports forbidden package %s; pkg/protocol must remain pure protocol & scrubbing per ARCHITECTURE_CONVERGENCE_RFC.md", name, pkg)
			}
		}
	}
	if prodFiles < 4 {
		t.Fatalf("expected >=4 production files in pkg/protocol, got %d", prodFiles)
	}
}

func TestUTF8TruncationNeverSplitsMultiByteRunes(t *testing.T) {
	s := "智能运维平台DoOps"
	for cut := 1; cut < len(s); cut++ {
		head := UTF8Head(s, cut)
		tail := UTF8Tail(s, cut)
		if !utf8.ValidString(head) || len(head) > cut {
			t.Fatalf("UTF8Head(%d) invalid or oversized: %q", cut, head)
		}
		if !utf8.ValidString(tail) || len(tail) > cut {
			t.Fatalf("UTF8Tail(%d) invalid or oversized: %q", cut, tail)
		}
	}
}

func TestRedactionCapabilitiesAndJSONRPCBuilders(t *testing.T) {
	t.Cleanup(func() { SetActiveModelSecrets(nil) })
	SetActiveModelSecrets([]string{"canary-model-secret-value-1234"})
	out := RedactSecretText("Bearer token-1234567890 and canary-model-secret-value-1234")
	if strings.Contains(out, "token-1234567890") || strings.Contains(out, "canary-model-secret-value-1234") {
		t.Fatalf("secret leaked: %q", out)
	}
	if !StructuredSSHCapabilityCompatible(StructuredSSHCapability()) {
		t.Fatal("StructuredSSHCapability must match itself")
	}
	if !UpgradeAuditCapabilityCompatible(UpgradeAuditCapability()) {
		t.Fatal("UpgradeAuditCapability must match itself")
	}
	if capMap := DetachedBackgroundCapability(5 * time.Minute); capMap["maxDuration"] != "5m0s" {
		t.Fatalf("unexpected DetachedBackgroundCapability: %#v", capMap)
	}
	streamed := BuildStreamedCommandSuccessResponse(42)
	resMap, _ := streamed.Result.(map[string]interface{})
	if !ResultHasStreamedCommandContent(resMap) {
		t.Fatalf("expected streamed structuredContent marker: %#v", streamed)
	}
}
