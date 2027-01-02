package agentserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/user/doops/protocol/api"
)

type BgTask struct {
	TaskID     string
	PID        int
	Cmd        *exec.Cmd
	LogPath    string
	Done       bool
	ExitCode   int
	FinishedAt time.Time     `json:"-" yaml:"-"`
	DoneField  chan struct{} `json:"-" yaml:"-"`
	cancel     context.CancelFunc
	Err        error `json:"-" yaml:"-"`
}

// sessionEntry 存储 Doops->doagent 会话映射、最近使用时间（用于 TTL 驱逐）及已注入目标事实摘要。
type SessionEntry struct {
	DoagentSessionID string `json:"-" yaml:"-"`
	lastUsed         time.Time
	targetFactsHash  string
}

type Gateway struct {
	mu sync.RWMutex

	// 异步任务注册表
	Tasks   map[string]*BgTask `json:"-" yaml:"-"`
	TasksMu sync.RWMutex       `json:"-" yaml:"-"`

	// Doops SessionID -> doagent SessionID 映射（带 TTL）
	SessionMap   map[string]*SessionEntry `json:"-" yaml:"-"`
	SessionMapMu sync.RWMutex             `json:"-" yaml:"-"`

	// Git HTTP handler is invoked only through the authorized reverse tunnel.
	GitHandler http.Handler `json:"-" yaml:"-"`

	proxyAllowHosts map[string]struct{}
	workersOnce     sync.Once

	// 交互式终端（PTY）注册表，与后台任务一样按 session 隔离。
	Terminals *terminalManager `json:"-" yaml:"-"`

	// Agent-owned live AI prompt turns (supports refresh/reconnect attach and cancel
	// independently of browser, doops-web, or Gateway tunnel restarts).
	liveTurns     *agentPromptTurnHub
	liveTurnsOnce sync.Once

	// Optional per-instance skills root override (defaults to agentSkillsRoot()).
	SkillsRoot string `json:"-" yaml:"-"`
}

func NewGateway() *Gateway {
	return &Gateway{
		Tasks:           make(map[string]*BgTask),
		SessionMap:      make(map[string]*SessionEntry),
		proxyAllowHosts: proxyAllowlistFromEnv(),
		Terminals:       NewTerminalManager(),
		liveTurns:       NewAgentPromptTurnHub(),
	}
}

// StartBackgroundWorkers starts the long-lived Agent housekeeping loops. Tests
// and short-lived protocol fixtures can construct a Gateway without spawning
// goroutines that outlive the fixture. The production Agent calls this once
// before serving its reverse tunnel.
func (gw *Gateway) StartBackgroundWorkers() {
	if gw == nil {
		return
	}
	gw.workersOnce.Do(func() {
		syncModelSecretScrubberFromDisk()
		gw.startSessionReaper()
		gw.startTaskReaper()
		gw.Terminals.startReaper()
	})
}

func proxyAllowlistFromEnv() map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, raw := range strings.Split(os.Getenv("DOOPS_PROXY_ALLOW_HOSTS"), ",") {
		host := strings.TrimSpace(strings.ToLower(raw))
		if host != "" {
			allowed[host] = struct{}{}
		}
	}
	return allowed
}

// SetProxyAllowlist replaces the exact upstream host allowlist used by proxy
// requests. An empty list intentionally rejects every proxy request.
func (gw *Gateway) SetProxyAllowlist(hosts []string) {
	allowed := make(map[string]struct{}, len(hosts))
	for _, host := range hosts {
		host = strings.TrimSpace(strings.ToLower(host))
		if host != "" {
			allowed[host] = struct{}{}
		}
	}
	gw.mu.Lock()
	gw.proxyAllowHosts = allowed
	gw.mu.Unlock()
}

func (gw *Gateway) proxyHostAllowed(host string) bool {
	gw.mu.RLock()
	defer gw.mu.RUnlock()
	_, ok := gw.proxyAllowHosts[strings.ToLower(strings.TrimSpace(host))]
	return ok
}

// startSessionReaper 定期驱逐超过 2 小时未使用的 doops->doagent 会话映射，防止 sessionMap 无限增长。
func (gw *Gateway) startSessionReaper() {
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			gw.SessionMapMu.Lock()
			expired := 0
			for k, v := range gw.SessionMap {
				if time.Since(v.lastUsed) > 2*time.Hour {
					delete(gw.SessionMap, k)
					expired++
				}
			}
			gw.SessionMapMu.Unlock()
			if expired > 0 {
				log.Printf("[session-reaper] 清理 %d 个超时会话映射", expired)
			}
		}
	}()
	log.Println("[session-reaper] ✅ Session reaper started (TTL=2h, interval=1h)")
}

func (gw *Gateway) startTaskReaper() {
	interval := time.Minute
	if maxAge := MaxCompletedTaskAge(); maxAge < 2*interval {
		interval = maxAge / 2
		if interval < 50*time.Millisecond {
			interval = 50 * time.Millisecond
		}
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			gw.TasksMu.Lock()
			gw.CleanupCompletedTasksLocked(MaxCompletedTaskAge())
			gw.TasksMu.Unlock()
		}
	}()
	log.Printf("[task-reaper] started (interval=%s)", interval)
}

// SetupGitHandler 配置原生的 Git HTTP 代理，并在每次收到 push 后通过钩子自动向
// ${DOOPS_WORKSPACE_ROOT:-/root/ws}/{sessionID} 释放代码
func (gw *Gateway) SetupGitHandler() {
	service, err := NewGitHTTPHandler("/tmp/repos", GitPostReceiveHookScript())
	if err != nil {
		log.Fatalf("Failed to setup git service: %v", err)
	}

	gw.GitHandler = http.StripPrefix("/git", service)
	log.Printf("   Git handler ready for Gateway reverse-tunnel requests")
}

func GitPostReceiveHookScript() string {
	return `#!/bin/bash
set -e
SESSION_ID=$(basename "$PWD" .git)
case "$SESSION_ID" in
  ""|.|..|*/*|*..*)
    echo "remote: ❌ doops-agent: refusing unsafe SESSION_ID: $SESSION_ID" >&2
    exit 1
    ;;
esac
WS_ROOT="${DOOPS_WORKSPACE_ROOT:-/root/ws}"
WS_ROOT="${WS_ROOT%/}"
DEST="${WS_ROOT}/${SESSION_ID}"
READY_FILE="$DEST/.doops-ready"
TARGET_REF=""
while read -r _oldrev _newrev _refname; do
    if [ -n "$_newrev" ] && [ "$_newrev" != "0000000000000000000000000000000000000000" ]; then
        TARGET_REF="$_newrev"
    fi
done
if [ -z "$TARGET_REF" ]; then
    if git rev-parse --verify --quiet refs/heads/master >/dev/null 2>&1; then
        TARGET_REF="refs/heads/master"
    else
        TARGET_REF="HEAD"
    fi
fi
echo "remote: 🚀 doops-agent: Preparing to deploy to $DEST"
mkdir -p "$DEST"
rm -f "$READY_FILE" "$READY_FILE.tmp"
git --work-tree="$DEST" clean -fdx
if ! git --work-tree="$DEST" checkout -f "$TARGET_REF"; then
    rm -f "$READY_FILE" "$READY_FILE.tmp"
    echo "remote: ❌ doops-agent: Checkout failed!" >&2
    exit 1
fi
COMMIT_SHA=$(git rev-parse "$TARGET_REF")
printf "%s\n" "$COMMIT_SHA" > "$READY_FILE.tmp"
mv "$READY_FILE.tmp" "$READY_FILE"
echo "remote: ✅ doops-agent: Successfully deployed code to $DEST"
`
}

// --- 异步后台任务管理 ---

// submitBgTask 提交一个完全脱离 PTY 的后台任务。
// 使用 setsid 创建独立进程组，输出重定向到日志文件，不受 PTY 生命周期影响。
func (gw *Gateway) SubmitBgTask(sessionID, command, logPath string) (*BgTask, error) {
	if err := ValidateSession(sessionID); err != nil {
		return nil, err
	}
	cmd, script, err := bashCommand(command)
	if err != nil {
		return nil, err
	}
	if script != nil {
		defer script.Close()
	}
	taskID := GenerateID()
	sessionRoot, err := workspacePath(sessionID)
	if err != nil {
		return nil, err
	}
	if logPath == "" {
		logPath = filepath.Join(sessionRoot, ".doops-tasks", taskID+".log")
	} else {
		resolved, err := resolveWorkspaceFilePath(sessionID, logPath)
		if err != nil {
			return nil, err
		}
		logPath = resolved
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		return nil, err
	}

	// 构造独立进程: setsid bash -c 'command' > logPath 2>&1
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 独立会话组

	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("cannot create log file %s: %w", logPath, err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile

	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("failed to start background task: %w", err)
	}

	task := &BgTask{
		TaskID:    taskID,
		PID:       cmd.Process.Pid,
		Cmd:       cmd,
		LogPath:   logPath,
		DoneField: make(chan struct{}),
	}
	taskCtx, cancel := context.WithCancel(context.Background())
	task.cancel = cancel

	gw.TasksMu.Lock()
	gw.CleanupCompletedTasksLocked(MaxCompletedTaskAge())
	gw.Tasks[taskID] = task
	gw.TasksMu.Unlock()

	// 后台等待进程结束并更新状态
	go func() {
		defer cancel()
		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()
		// The log file is also this task's standard output, so a leftover pipe
		// holder after the group cleanup is reported instead of ending in unknown.
		err := waitProcessGroupWithHolder(taskCtx, task.PID, waitDone, &pipeHolder{})
		if residual := ResidualProcessesTerminatedFrom(err); residual != nil {
			// The command finished; only leftover same-group background
			// processes were cleaned up. Keep the leader's real exit status.
			log.Printf("Background task %s: %v", taskID, residual)
			err = residual.LeaderErr
		}
		if logFile != nil {
			state := "CMD FINISH"
			if errors.Is(err, ErrExecutionOutcomeUnknown) {
				state = "CMD OUTCOME UNKNOWN"
			}
			logFile.WriteString(fmt.Sprintf("\n========== [%s: %s (Err: %v)] ==========\n\n", state, time.Now().Format(time.RFC3339), err))
			logFile.Close()
		}
		gw.TasksMu.Lock()
		task.Err = err
		task.Done = !errors.Is(err, ErrExecutionOutcomeUnknown)
		task.FinishedAt = time.Now()
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				task.ExitCode = exitErr.ExitCode()
			} else {
				task.ExitCode = -1
			}
		}
		gw.CleanupCompletedTasksLocked(MaxCompletedTaskAge())
		gw.TasksMu.Unlock()
		close(task.DoneField)
		log.Printf("Background task %s: done=%t exit=%d err=%v", taskID, task.Done, task.ExitCode, err)
	}()

	log.Printf("🚀 Background task submitted: id=%s pid=%d log=%s", taskID, task.PID, logPath)
	return task, nil
}

func (gw *Gateway) CleanupCompletedTasksLocked(maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	now := time.Now()
	for id, task := range gw.Tasks {
		if task != nil && !task.FinishedAt.IsZero() && now.Sub(task.FinishedAt) > maxAge {
			delete(gw.Tasks, id)
		}
	}
}

// getTaskStatus 获取异步任务的状态和日志尾部。
func (gw *Gateway) GetTaskStatus(taskID string, lines int) (*api.TaskInfo, error) {
	gw.TasksMu.RLock()
	task, ok := gw.Tasks[taskID]
	if ok {
		snapshot := *task
		task = &snapshot
	}
	gw.TasksMu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}

	if lines <= 0 {
		lines = 30
	}

	status := "running"
	if errors.Is(task.Err, ErrExecutionOutcomeUnknown) {
		status = "unknown"
	} else if task.Done {
		if task.ExitCode == 0 {
			status = "done"
		} else {
			status = "failed"
		}
	}

	// 读取日志尾部
	var logTail string
	tailCmd := exec.Command("tail", "-n", strconv.Itoa(lines), task.LogPath)
	if out, err := tailCmd.Output(); err == nil {
		logTail = string(out)
	}

	return &api.TaskInfo{
		TaskID:   task.TaskID,
		PID:      task.PID,
		Status:   status,
		ExitCode: task.ExitCode,
		LogPath:  task.LogPath,
		LogTail:  logTail,
	}, nil
}

// generateID 生成 8 字节 hex 随机 ID，用于 sentinel 和 taskID。
func GenerateID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
