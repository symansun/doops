package agentserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileLibraryRootResolutionAndValidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(fileLibraryDataDirEnv, tmp)
	t.Setenv(FileLibraryRootEnv, "")

	got, err := fileLibraryRoot()
	if err != nil {
		t.Fatalf("fileLibraryRoot from DOOPS_DATA_DIR: %v", err)
	}
	want := filepath.Join(tmp, "files")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	custom := filepath.Join(tmp, "custom-lib")
	t.Setenv(FileLibraryRootEnv, custom)
	got, err = fileLibraryRoot()
	if err != nil {
		t.Fatalf("fileLibraryRoot from DOOPS_FILE_LIBRARY_ROOT: %v", err)
	}
	if got != custom {
		t.Fatalf("got %q, want %q", got, custom)
	}

	t.Setenv(FileLibraryRootEnv, "relative/path")
	if _, err := fileLibraryRoot(); err == nil {
		t.Fatal("expected relative DOOPS_FILE_LIBRARY_ROOT to fail closed")
	}

	t.Setenv(FileLibraryRootEnv, "/")
	if _, err := fileLibraryRoot(); err == nil {
		t.Fatal("expected root / DOOPS_FILE_LIBRARY_ROOT to fail closed")
	}
}

func TestFileLibraryNestedReadWriteAndTraversalRejection(t *testing.T) {
	tmp := t.TempDir()
	libRoot := filepath.Join(tmp, "files")
	t.Setenv(FileLibraryRootEnv, libRoot)
	t.Setenv("DOOPS_WORKSPACE_ROOT", filepath.Join(tmp, "ws"))

	ensured, err := ensureFileLibraryLayout()
	if err != nil {
		t.Fatalf("ensureFileLibraryLayout: %v", err)
	}
	if ensured != libRoot {
		t.Fatalf("got %q, want %q", ensured, libRoot)
	}
	for _, sub := range []string{"knowledge/runbooks", "security-reports/host", "security-reports/code", "security-reports/web", "exports", "shared"} {
		info, err := os.Stat(filepath.Join(libRoot, sub))
		if err != nil || !info.IsDir() {
			t.Fatalf("expected standard subdir %s to exist: %v", sub, err)
		}
	}

	targetFile := filepath.Join(libRoot, "knowledge", "runbooks", "nginx-reload.md")
	writeArgs, _ := json.Marshal(map[string]string{
		"session_id": "fl-sess-1",
		"path":       targetFile,
		"content":    "# Nginx Reload\n\nRun `nginx -t` first.\n",
	})
	if out, err := HandleFileWrite(writeArgs); err != nil || !strings.Contains(out, targetFile) {
		t.Fatalf("handleFileWrite nested file library failed: out=%q err=%v", out, err)
	}

	readArgs, _ := json.Marshal(map[string]string{
		"session_id": "fl-sess-1",
		"path":       targetFile,
	})
	content, err := HandleFileRead(readArgs)
	if err != nil {
		t.Fatalf("handleFileRead nested file library failed: %v", err)
	}
	if !strings.Contains(content, "nginx -t") {
		t.Fatalf("unexpected file content: %q", content)
	}

	// Base64 binary write to security-reports/web succeeds cleanly.
	pdfPath := filepath.Join(libRoot, "security-reports", "web", "sample.pdf")
	b64Args, _ := json.Marshal(map[string]string{
		"session_id": "fl-sess-1",
		"path":       pdfPath,
		"encoding":   "base64",
		"content":    base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\x00binary")),
	})
	if _, err := HandleFileWrite(b64Args); err != nil {
		t.Fatalf("handleFileWrite base64 into file library failed: %v", err)
	}

	// Traversal outside file library must fail closed.
	escapeArgs, _ := json.Marshal(map[string]string{
		"session_id": "fl-sess-1",
		"path":       filepath.Join(libRoot, "..", "escape.txt"),
		"content":    "nope",
	})
	if _, err := HandleFileWrite(escapeArgs); err == nil {
		t.Fatal("expected traversal outside file library root to fail closed")
	}

	// Recursive document listing finds nested markdown docs and skips binary PDFs.
	docs, err := listFileLibraryTextDocuments(libRoot)
	if err != nil {
		t.Fatalf("listFileLibraryTextDocuments: %v", err)
	}
	if len(docs) != 1 || docs[0].Name != "knowledge/runbooks/nginx-reload.md" {
		t.Fatalf("unexpected docs listing: %+v", docs)
	}
}

func TestHandleKBReadMCPCallUnifiedFileLibrary(t *testing.T) {
	flDir := filepath.Join(t.TempDir(), "files")
	t.Setenv("DOOPS_FILE_LIBRARY_ROOT", flDir)

	postmortemPath := filepath.Join(flDir, "knowledge", "postmortems", "2026-12-gateway-timeout.md")
	runbookPath := filepath.Join(flDir, "knowledge", "runbooks", "ingress-drain.md")
	if err := os.MkdirAll(filepath.Dir(postmortemPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(runbookPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(postmortemPath, []byte("# 入口网关超时事故复盘\n\n根因：连接池耗尽导致上游 504。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runbookPath, []byte("# Ingress 节点摘流预案\n\n执行滚动摘流并核查就绪探针。\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. list
	listOut, err := handleKBReadMCPCall(context.Background(), "sess-fl-1", json.RawMessage(`{"operation":"list"}`))
	if err != nil {
		t.Fatalf("list failed: %v", err)
	}
	var listed struct {
		Storage   string `json:"storage"`
		Total     int    `json:"total"`
		Documents []struct {
			Name string `json:"name"`
		} `json:"documents"`
	}
	if err := json.Unmarshal([]byte(listOut), &listed); err != nil {
		t.Fatalf("decode list: %v (%s)", err, listOut)
	}
	if listed.Storage != "agent_file_library" || listed.Total != 2 {
		t.Fatalf("unexpected list output: %s", listOut)
	}

	// 2. search with category filter
	searchOut, err := handleKBReadMCPCall(context.Background(), "sess-fl-1", json.RawMessage(`{"operation":"search","query":"连接池 504","category":"postmortem"}`))
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if !strings.Contains(searchOut, "入口网关超时事故复盘") || strings.Contains(searchOut, "Ingress 节点摘流预案") {
		t.Fatalf("unexpected search output: %s", searchOut)
	}

	// 3. read by relative path under file library
	readOut, err := handleKBReadMCPCall(context.Background(), "sess-fl-1", json.RawMessage(`{"operation":"read","name":"knowledge/runbooks/ingress-drain.md"}`))
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if !strings.Contains(readOut, "Ingress 节点摘流预案") {
		t.Fatalf("unexpected read content: %s", readOut)
	}

	// 4. reject path traversal outside file library root
	if _, err := handleKBReadMCPCall(context.Background(), "sess-fl-1", json.RawMessage(`{"operation":"read","name":"../../etc/passwd"}`)); err == nil {
		t.Fatalf("expected path traversal outside file library root to fail")
	}
}
