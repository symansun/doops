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
	enrollOut := RedactSecretText("standalone dga_aen_aen_0123456789abcdef01234567_syntheticcanary0123456789abcdef")
	if strings.Contains(enrollOut, "syntheticcanary") {
		t.Fatalf("agent enrollment token leaked: %q", enrollOut)
	}
	if !StructuredSSHCapabilityCompatible(StructuredSSHCapability()) {
		t.Fatal("StructuredSSHCapability must match itself")
	}
	if !SSHStdinCapabilityCompatible(SSHStdinCapability()) || SSHStdinCapabilityCompatible(map[string]interface{}{"schemaVersion": "wrong"}) {
		t.Fatal("SSHStdinCapability compatibility check failed")
	}
	if !ShellStdinCapabilityCompatible(ShellStdinCapability()) || ShellStdinCapabilityCompatible(map[string]interface{}{"schemaVersion": "wrong"}) {
		t.Fatal("ShellStdinCapability compatibility check failed")
	}
	if !SSHSFTPExecCapabilityCompatible(SSHSFTPExecCapability()) || SSHSFTPExecCapabilityCompatible(map[string]interface{}{"schemaVersion": "wrong"}) {
		t.Fatal("SSHSFTPExecCapability compatibility check failed")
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

func TestScrubURLCredentialsBoundary(t *testing.T) {
	for _, test := range []struct {
		name string
		in   string
		want string
	}{
		{
			name: "drops userinfo query and fragment",
			in:   `Get "https://user:pw-canary@host:8443/a/b?token=token-canary#f": refused`,
			want: `Get "https://host:8443/a/b": refused`,
		},
		{
			name: "keeps non-url bytes",
			in:   "prefix\tpostgres://u:PASSWORD@db:5432/app?q=1\n中文",
			want: "prefix\tpostgres://db:5432/app\n中文",
		},
		{
			name: "fails closed on malformed path",
			in:   `Get "http://host:8443/a/%zz?token=token-canary": refused`,
			want: `Get "<unparsable-url>": refused`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ScrubURLCredentials(test.in); got != test.want {
				t.Fatalf("ScrubURLCredentials(%q) = %q, want %q", test.in, got, test.want)
			}
		})
	}
}
