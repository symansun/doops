package server

import (
	"encoding/base64"
	"encoding/json"
	"github.com/user/doops/agent/pkg/agentserver"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspacePullBundleBeginAndChunk(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DOOPS_WORKSPACE_ROOT", root)
	session := "pull-smoke"
	ws := filepath.Join(root, session)
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "course.tgz"), []byte("course bundle content"), 0644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}

	beginJSON, err := agentserver.HandleWorkspacePullBegin(mustJSON(t, map[string]interface{}{"session_id": session}))
	if err != nil {
		t.Fatalf("pull begin: %v", err)
	}
	var begin agentserver.WorkspacePullBeginResult
	if err := json.Unmarshal([]byte(beginJSON), &begin); err != nil {
		t.Fatalf("decode pull begin: %v", err)
	}
	if begin.BundleID == "" || begin.Size <= 0 || begin.SHA256 == "" {
		t.Fatalf("incomplete bundle metadata: %+v", begin)
	}

	chunkJSON, err := agentserver.HandleWorkspacePullChunk(mustJSON(t, map[string]interface{}{
		"bundle_id": begin.BundleID,
		"offset":    0,
		"limit":     32,
	}))
	if err != nil {
		t.Fatalf("pull chunk: %v", err)
	}
	var chunk agentserver.WorkspacePullChunkResult
	if err := json.Unmarshal([]byte(chunkJSON), &chunk); err != nil {
		t.Fatalf("decode chunk: %v", err)
	}
	if chunk.BundleID != begin.BundleID || chunk.NextOffset <= 0 || chunk.DataB64 == "" {
		t.Fatalf("bad chunk metadata: %+v", chunk)
	}
	if _, err := base64.StdEncoding.DecodeString(chunk.DataB64); err != nil {
		t.Fatalf("decode chunk data: %v", err)
	}
}

func TestWorkspacePullExportsCurrentSnapshotAcrossBranches(t *testing.T) {
	for _, branch := range []string{"main", "stale-master", "detached"} {
		t.Run(branch, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("DOOPS_WORKSPACE_ROOT", root)
			t.Setenv("TMPDIR", t.TempDir())
			session := "pull-branch-" + agentserver.GenerateID()
			workspace := filepath.Join(root, session)
			if err := os.Mkdir(workspace, 0755); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = workspace
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git("init", "-b", "main")
			git("config", "user.name", "test")
			git("config", "user.email", "test@example.invalid")
			artifact := filepath.Join(workspace, "artifact.txt")
			if err := os.WriteFile(artifact, []byte("old-artifact"), 0644); err != nil {
				t.Fatal(err)
			}
			git("add", "artifact.txt")
			git("-c", "commit.gpgsign=false", "commit", "-m", "initial")
			if branch == "stale-master" {
				git("branch", "master")
			} else if branch == "detached" {
				git("checkout", "--detach")
			}
			originalBranch := git("rev-parse", "--abbrev-ref", "HEAD")
			if err := os.WriteFile(artifact, []byte("new-artifact"), 0644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(filepath.Join("/tmp/repos", session+".git")) })
			payload, err := agentserver.HandleWorkspacePullBegin(mustJSON(t, map[string]interface{}{"session_id": session}))
			if err != nil {
				t.Fatal(err)
			}
			var result agentserver.WorkspacePullBeginResult
			if err := json.Unmarshal([]byte(payload), &result); err != nil {
				t.Fatal(err)
			}
			bundle := agentserver.WorkspacePullBundlePath(result.BundleID)
			t.Cleanup(func() { _ = os.Remove(bundle) })
			restored := filepath.Join(t.TempDir(), "restored")
			git("clone", "-b", "master", bundle, restored)
			content, err := os.ReadFile(filepath.Join(restored, "artifact.txt"))
			if err != nil || string(content) != "new-artifact" {
				t.Fatalf("exported artifact = %q, err=%v", content, err)
			}
			if got := git("rev-parse", "--abbrev-ref", "HEAD"); got != originalBranch {
				t.Fatalf("export changed active branch from %s to %s", originalBranch, got)
			}
			if branch == "stale-master" && git("show", "master:artifact.txt") != "old-artifact" {
				t.Fatal("export changed the user's master branch")
			}
		})
	}
}
