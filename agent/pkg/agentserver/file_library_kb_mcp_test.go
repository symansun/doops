package agentserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
