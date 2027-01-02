package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Pull syncs a remote session workspace back to a local directory using the
// same Git transport model as Push. read remains a small-text viewing command.
func Pull(server Server, dest, sessionID string) error {
	return pullWorkspace(server, dest, sessionID, "gateway", "", "", "")
}

func pullWorkspace(server Server, dest, sessionID, storage, credential, token, commit string) error {
	return pullWorkspaceWithForce(server, dest, sessionID, storage, credential, token, commit, false)
}

func pullWorkspaceWithForce(server Server, dest, sessionID, storage, credential, token, commit string, force bool) error {
	mode, err := normalizeStorageMode(storage)
	if err != nil {
		return err
	}
	if mode == "cos" {
		return pullCOSWithForce(server, dest, sessionID, credential, token, commit, force, nil)
	}
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("session ID 必传：请通过 -session 指定要拉取的远端工作区")
	}
	if strings.TrimSpace(dest) == "" {
		dest = sessionID
	}
	absDest, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("解析目标路径失败: %v", err)
	}
	if err := checkPullDestinationSafe(absDest, force); err != nil {
		return err
	}

	token, err = ResolveToken(server)
	if err != nil {
		return err
	}
	gitURL, err := buildGitRemoteURLForServer(server, sessionID, true)
	if err != nil {
		return err
	}

	fmt.Printf("📦 正在让远端工作区生成 Git 快照: /root/ws/%s\n", sessionID)
	client := NewMCPClient(server, NewSessionStore(), sessionID, false)
	client.Token = token
	output, err := client.CallAndCapture("doops_shell", map[string]interface{}{
		"command": buildGitWorkspaceCommitCommand(sessionID),
	})
	client.Close()
	if err != nil {
		return fmt.Errorf("远端工作区生成 Git 快照失败: %v", err)
	}
	snapshotCommit, err := pullSnapshotCommit(output)
	if err != nil {
		return err
	}
	fmt.Printf("✅ 远端快照已生成: %s\n", snapshotCommit)

	if err := pullGitWorkspaceWithForce(gitURL, token, absDest, snapshotCommit, force); err != nil {
		return err
	}
	fmt.Printf("✅ 已拉取远端工作区到本地: %s\n", absDest)
	return nil
}

// checkPullDestinationSafe rejects symlink targets and refuses to overwrite an
// existing non-empty directory or Git repository unless --force is specified.
func checkPullDestinationSafe(dest string, force bool) error {
	info, err := os.Lstat(dest)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("检查目标路径失败: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝拉取到符号链接路径: %s", dest)
	}
	if !info.IsDir() {
		return fmt.Errorf("目标路径已存在且不是目录: %s", dest)
	}
	if _, err := os.Lstat(filepath.Join(dest, ".git")); err == nil {
		if !force {
			return fmt.Errorf("目标目录已是 Git 仓库，为防 reset --hard 破坏本地提交拒绝覆盖: %s（请指定新目录或显式传 --force）", dest)
		}
		return nil
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return fmt.Errorf("读取目标目录失败: %v", err)
	}
	if len(entries) > 0 && !force {
		return fmt.Errorf("目标目录已存在且非空: %s（请指定新目录或显式传 --force）", dest)
	}
	return nil
}

func pullSnapshotCommit(output string) (string, error) {
	var commit string
	for _, line := range strings.Split(output, "\n") {
		value, found := strings.CutPrefix(line, "pull-commit:")
		if !found {
			continue
		}
		if commit != "" || !validWorkspaceCommit(value) {
			return "", fmt.Errorf("invalid pull snapshot commit response")
		}
		commit = strings.TrimSpace(value)
	}
	if commit == "" {
		return "", fmt.Errorf("remote workspace returned no pull snapshot commit")
	}
	return commit, nil
}

func buildGitWorkspaceCommitCommand(sessionID string) string {
	repoPath := "/tmp/repos/" + sessionID + ".git"
	git := `git --git-dir ` + shellQuote(repoPath) + ` --work-tree "$ws_path"`
	return strings.Join([]string{
		"set -e",
		`ws_root="${DOOPS_WORKSPACE_ROOT:-/root/ws}"`,
		`ws_root="${ws_root%/}"`,
		`ws_path="$ws_root/"` + shellQuote(sessionID),
		`test -d "$ws_path"`,
		"mkdir -p /tmp/repos",
		"if [ ! -d " + shellQuote(repoPath) + " ]; then git init --bare " + shellQuote(repoPath) + " >/dev/null; fi",
		`cd "$ws_path"`,
		// A private index leaves the source .git and the deployment index untouched.
		"snapshot=$(mktemp -d)",
		"trap 'rm -rf \"$snapshot\"' EXIT",
		"export GIT_INDEX_FILE=\"$snapshot/index\"",
		git + " read-tree --empty",
		// Enumerate files explicitly so nested repositories cannot become gitlinks.
		"find . -name .git -prune -o \\( -type f -o -type l \\) -print0 > \"$snapshot/paths\"",
		"while IFS= read -r -d '' path; do printf '%s\\0' \"${path#./}\"; done < \"$snapshot/paths\" > \"$snapshot/files\"",
		"LC_ALL=C sort -z -o \"$snapshot/files\" \"$snapshot/files\"",
		git + " update-index --add -z --stdin < \"$snapshot/files\"",
		"tree=$(" + git + " write-tree)",
		git + " ls-tree -r -z --name-only \"$tree\" > \"$snapshot/tree-files\"",
		"LC_ALL=C sort -z -o \"$snapshot/tree-files\" \"$snapshot/tree-files\"",
		"cmp \"$snapshot/files\" \"$snapshot/tree-files\"",
		"commit=$(" + git + " -c user.name=doops -c user.email=doops@localhost -c commit.gpgsign=false commit-tree \"$tree\" -m DoopsPullSnapshot)",
		// Updating a download ref does not run receive-pack's deployment hook.
		git + " update-ref refs/heads/doops-pull \"$commit\"",
		"printf 'pull-commit:%s\\n' \"$commit\"",
	}, "\n")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func pullGitWorkspace(gitURL, token, dest, commit string) error {
	return pullGitWorkspaceWithForce(gitURL, token, dest, commit, false)
}

func pullGitWorkspaceWithForce(gitURL, token, dest, commit string, force bool) error {
	if !validWorkspaceCommit(commit) {
		return fmt.Errorf("invalid pull snapshot commit")
	}
	if err := checkPullDestinationSafe(dest, force); err != nil {
		return err
	}
	gitEnv, cleanupGitAuth, err := prepareGitAuthEnvironment(token)
	if err != nil {
		return err
	}
	defer cleanupGitAuth()

	existingRepo := false
	if _, err := os.Stat(filepath.Join(dest, ".git")); err == nil {
		existingRepo = true
	}

	if !existingRepo {
		if err := runGit(gitEnv, "", "init", "-b", "master", dest); err != nil {
			return err
		}
	}
	fmt.Printf("⬇️  正在拉取远端工作区快照 %s 到: %s\n", commit, dest)
	if err := runGit(gitEnv, dest, "fetch", "--no-tags", gitURL, commit); err != nil {
		return err
	}
	return runGit(gitEnv, dest, "reset", "--hard", commit)
}

func runGit(env []string, dir string, args ...string) error {
	gitArgs := append([]string{"-c", "credential.helper="}, args...)
	cmd := exec.Command("git", gitArgs...)
	cmd.Env = env
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := runIsolatedGitCommand(cmd); err != nil {
		return fmt.Errorf("git %v failed: %v", redactGitArgs(args), err)
	}
	return nil
}
