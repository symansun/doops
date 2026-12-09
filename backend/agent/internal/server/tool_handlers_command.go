package server

// Tool handlers that run or report commands inside the target: a shell
// command, an SSH command, a background command and its task status.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
)

func (gw *Gateway) handleToolShell(call toolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress, writePolicyDenial := call.ctx, call.reqID, call.args, call.writeJSON, call.sessionID, call.pushProgress, call.writePolicyDenial
	var args api.ShellParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, "invalid shell arguments"))
		return
	}
	sudoUser := strings.TrimSpace(args.SudoUser)
	if sudoUser != "" && !validSudoUsername(sudoUser) {
		writeJSON(buildErrorResponse(reqID, -32602, "invalid sudo_user"))
		return
	}
	if (sudoUser != "" || strings.TrimSpace(args.SudoAuthHandle) != "" || strings.TrimSpace(args.SudoCredentialRef) != "") && !args.Sudo {
		writeJSON(buildErrorResponse(reqID, -32602, "sudo_user and sudo_credential_ref require sudo=true"))
		return
	}

	var sudoPassword string
	if strings.TrimSpace(args.SudoAuthHandle) != "" {
		var authErr error
		sudoPassword, authErr = consumeSudoAuthHandle(args.SudoAuthHandle)
		if authErr != nil {
			writeJSON(buildErrorResponse(reqID, -32603, authErr.Error()))
			return
		}
		defer func() { sudoPassword = "" }()
	}

	log.Printf("🖥️  WS Exec: [%s] sudo=%v", sessionID, args.Sudo)

	// 放弃过度设计的 PTY Sentinel 模式，换用标准 os/exec Streaming
	execCtx, cancelExec, timeout := toolDeadline(ctx, call.gatewayTimeoutMS)
	defer releaseToolDeadline(execCtx, cancelExec)
	var (
		cmd        *exec.Cmd
		stdoutPipe io.ReadCloser
		stderrPipe io.ReadCloser
		cleanupFn  func()
		err        error
	)
	if args.Sudo {
		cmd, stdoutPipe, stderrPipe, cleanupFn, err = executeRawSudoCommand(execCtx, args.Command, sudoUser, sudoPassword)
		defer cleanupFn()
	} else {
		cmd, stdoutPipe, stderrPipe, err = executeRawCommand(execCtx, args.Command)
	}
	if err != nil {
		if writePolicyDenial(err) {
			return
		}
		resultText := "Error starting command: " + err.Error()
		writeJSON(buildToolErrorResponse(reqID, resultText))
		return
	}

	cmdErr := waitCommandStreams(execCtx, cmd, stdoutPipe, stderrPipe, pushProgress, true)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, cmdErr, writeJSON) {
		return
	}
	if errors.Is(cmdErr, errExecutionOutcomeUnknown) {
		log.Printf("⚠️  WS outcome unknown: [%s] %v", sessionID, cmdErr)
		writeJSON(buildErrorResponse(reqID, -32603, cmdErr.Error()))
		return
	}
	if execCtx.Err() != nil {
		writeJSON(buildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	writeSessionCommandAudit(sessionID, args.Command, currentCommandExit(cmdErr))

	if cmdErr != nil {
		finalText := fmt.Sprintf("Command failed with error: %v", cmdErr)
		writeJSON(buildToolErrorResponse(reqID, finalText))
	} else {
		writeJSON(buildStreamedCommandSuccessResponse(reqID))
	}
}

func (gw *Gateway) handleToolSSH(call toolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress := call.ctx, call.reqID, call.args, call.writeJSON, call.sessionID, call.pushProgress
	var args api.SSHParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, "invalid SSH arguments"))
		return
	}
	log.Printf("🔐 WS SSH: [%s] host=%s port=%d options=%d remote_args=%d managed_auth=%v sudo=%v",
		sessionID, args.Host, args.Port, len(args.Options), len(args.Command), strings.TrimSpace(args.SSHAuthHandle) != "", args.Sudo)

	spec, remoteCmd, err := buildSSHDialSpec(args)
	if err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	if spec.SessionID == "" {
		spec.SessionID = sessionID
	}

	var consumed *consumedSSHAuth
	if strings.TrimSpace(args.SSHAuthHandle) != "" {
		consumed, err = consumeSSHAuthHandle(args.SSHAuthHandle)
		if err != nil {
			writeJSON(buildErrorResponse(reqID, -32603, err.Error()))
			return
		}
		defer consumed.Wipe()
		if spec.Username == "" && consumed.Username != "" {
			spec.Username = consumed.Username
		}
		spec.Password = consumed.Password
		spec.PrivateKeyPEM = consumed.PrivateKey
		spec.Passphrase = consumed.Passphrase
		spec.CredentialID = consumed.CredentialID
		spec.VersionID = consumed.VersionID
		if consumed.Password != "" {
			spec.RedactionValues = append(spec.RedactionValues, consumed.Password)
		}
		if spec.Sudo {
			if consumed.SudoPassword != "" {
				spec.SudoPassword = consumed.SudoPassword
			} else if consumed.Password != "" {
				spec.SudoPassword = consumed.Password
			}
			if spec.SudoPassword != "" {
				spec.RedactionValues = append(spec.RedactionValues, spec.SudoPassword)
			}
		}
	}
	if strings.TrimSpace(args.SudoAuthHandle) != "" {
		sudoPW, sudoErr := consumeSudoAuthHandle(args.SudoAuthHandle)
		if sudoErr != nil {
			writeJSON(buildErrorResponse(reqID, -32603, sudoErr.Error()))
			return
		}
		spec.SudoPassword = sudoPW
		defer func() { spec.SudoPassword = "" }()
		spec.RedactionValues = append(spec.RedactionValues, sudoPW)
	}
	wipeJumpHops, jumpAuthErr := consumeSSHJumpHopHandles(&spec)
	if jumpAuthErr != nil {
		writeJSON(buildErrorResponse(reqID, -32603, jumpAuthErr.Error()))
		return
	}
	defer wipeJumpHops()

	execCtx, cancelExec, timeout := toolDeadline(ctx, call.gatewayTimeoutMS)
	defer releaseToolDeadline(execCtx, cancelExec)

	exitCode, preExec, cmdErr := runNativeSSHExec(execCtx, spec, remoteCmd, pushProgress, pushProgress)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, cmdErr, writeJSON) {
		return
	}
	if errors.Is(cmdErr, errExecutionOutcomeUnknown) {
		log.Printf("⚠️  WS outcome unknown: [%s] %v", sessionID, cmdErr)
		writeJSON(buildErrorResponse(reqID, -32603, cmdErr.Error()))
		return
	}
	if execCtx.Err() != nil {
		writeJSON(buildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	writeSessionCommandAudit(sessionID, sshAuditSummary(args), cmdErr)
	if cmdErr != nil {
		extra := map[string]interface{}{"sshExitCode": exitCode}
		if preExec {
			extra["sshPreExecFailure"] = true
		}
		writeJSON(buildStructuredToolErrorResponse(
			reqID,
			fmt.Sprintf("SSH command failed: %v", cmdErr),
			extra,
		))
	} else {
		writeJSON(buildStreamedCommandSuccessResponse(reqID))
	}
}

func (gw *Gateway) handleToolBackground(call toolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress, writePolicyDenial := call.ctx, call.reqID, call.args, call.writeJSON, call.sessionID, call.pushProgress, call.writePolicyDenial
	var args api.BgExecParams
	json.Unmarshal(argBytes, &args)
	log.Printf("🚀 WS doops_bg: [%s]", sessionID)
	if ctx.Err() != nil {
		writeJSON(buildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	task, err := gw.submitBgTask(sessionID, args.Command, args.LogPath)
	if err != nil {
		if writePolicyDenial(err) {
			return
		}
		writeJSON(buildErrorResponse(reqID, -32603, "Task failed: "+err.Error()))
		return
	}
	defer task.cancel()
	stopCancellation := context.AfterFunc(ctx, task.cancel)
	defer stopCancellation()
	pushProgress(rawNotification(fmt.Sprintf("Task submitted.\nTaskID: %s\nPID: %d\nLog: %s\n", task.TaskID, task.PID, task.LogPath)))
	logReader, logErr := os.Open(task.LogPath)
	if logErr != nil {
		task.cancel()
		<-task.done
	} else {
		defer logReader.Close()
		buffer := make([]byte, 32<<10)
		pendingText := make([]byte, 0, 32<<10)
		publishLog := func(data []byte, final bool) {
			pendingText = append(pendingText, data...)
			complete := len(pendingText)
			if !final {
				complete = 0
				for complete < len(pendingText) && utf8.FullRune(pendingText[complete:]) {
					_, size := utf8.DecodeRune(pendingText[complete:])
					complete += size
				}
			}
			if complete != 0 {
				pushProgress(rawNotification(string(pendingText[:complete])))
				pendingText = append(pendingText[:0], pendingText[complete:]...)
			}
		}
		readLog := func() error {
			for {
				n, err := logReader.Read(buffer)
				if n != 0 {
					publishLog(buffer[:n], false)
				}
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
			}
		}
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
	streamLogs:
		for {
			if logErr = readLog(); logErr != nil {
				task.cancel()
				<-task.done
				break
			}
			select {
			case <-ticker.C:
			case <-task.done:
				logErr = readLog()
				break streamLogs
			case <-ctx.Done():
				task.cancel()
				<-task.done
				logErr = readLog()
				break streamLogs
			}
		}
		publishLog(nil, true)
	}
	if errors.Is(task.err, errExecutionOutcomeUnknown) {
		writeJSON(buildErrorResponse(reqID, -32603, task.err.Error()))
	} else if ctx.Err() != nil {
		writeJSON(buildErrorResponse(reqID, -32007, "operation canceled"))
	} else if logErr != nil {
		writeJSON(buildToolErrorResponse(reqID, "background_log_unavailable"))
	} else if task.err != nil {
		writeJSON(buildToolErrorResponse(reqID, fmt.Sprintf("Task failed.\nTaskID: %s\nExitCode: %d", task.TaskID, task.ExitCode)))
	} else {
		writeJSON(buildSuccessResponse(reqID, fmt.Sprintf("Task complete.\nTaskID: %s\nExitCode: %d", task.TaskID, task.ExitCode)))
	}
}

func (gw *Gateway) handleToolTaskStatus(call toolInvocation) {
	reqID, argBytes, writeJSON := call.reqID, call.args, call.writeJSON
	var args api.TaskStatusParams
	json.Unmarshal(argBytes, &args)
	info, err := gw.getTaskStatus(args.TaskID, args.Lines)
	if err != nil {
		writeJSON(buildErrorResponse(reqID, -32603, err.Error()))
	} else {
		resultText := fmt.Sprintf("TaskID: %s\nPID: %d\nStatus: %s\nExitCode: %d\nLog: %s\n---\n%s",
			info.TaskID, info.PID, info.Status, info.ExitCode, info.LogPath, info.LogTail)
		writeJSON(buildSuccessResponse(reqID, resultText))
	}
}

// handleToolSSHInspect executes the fixed, read-only SSH inspection collection.
// It deliberately rejects command arguments so callers cannot turn this route
// into a general SSH shell.
func (gw *Gateway) handleToolSSHInspect(call toolInvocation) {
	var args api.SSHParams
	if err := json.Unmarshal(call.args, &args); err != nil || len(args.Command) != 0 {
		call.writeJSON(buildErrorResponse(call.reqID, -32602, "doops_ssh_inspect accepts no custom command"))
		return
	}
	spec, _, err := buildSSHDialSpec(args)
	if err != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32602, err.Error()))
		return
	}
	if spec.SessionID == "" {
		spec.SessionID = call.sessionID
	}
	if strings.TrimSpace(args.SSHAuthHandle) != "" {
		consumed, e := consumeSSHAuthHandle(args.SSHAuthHandle)
		if e != nil {
			call.writeJSON(buildErrorResponse(call.reqID, -32603, e.Error()))
			return
		}
		defer consumed.Wipe()
		if spec.Username == "" {
			spec.Username = consumed.Username
		}
		spec.Password = consumed.Password
		spec.PrivateKeyPEM = consumed.PrivateKey
		spec.Passphrase = consumed.Passphrase
		spec.CredentialID = consumed.CredentialID
		spec.VersionID = consumed.VersionID
		spec.RedactionValues = append(spec.RedactionValues, consumed.Password)
	}
	wipeJumpHops, jumpAuthErr := consumeSSHJumpHopHandles(&spec)
	if jumpAuthErr != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32603, jumpAuthErr.Error()))
		return
	}
	defer wipeJumpHops()
	report, e := runSSHHostInspect(call.ctx, spec, sshInspectOptions{})
	if e != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32003, e.Error()))
		return
	}
	call.writeJSON(map[string]interface{}{"jsonrpc": "2.0", "id": call.reqID, "result": report})
}

// handleToolSSHSFTP runs read-only SFTP v3 operations (list, stat, read) over
// the converged pure-Go SSH engine.
func (gw *Gateway) handleToolSSHSFTP(call toolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID := call.ctx, call.reqID, call.args, call.writeJSON, call.sessionID
	var args api.SSHSFTPParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, "invalid SSH SFTP arguments"))
		return
	}
	if _, err := validateSSHSFTPRequest(args); err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	spec, err := buildSSHSFTPDialSpec(args)
	if err != nil {
		writeJSON(buildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	if spec.SessionID == "" {
		spec.SessionID = sessionID
	}
	log.Printf("📁 WS SSH SFTP: [%s] op=%s host=%s port=%d managed_auth=%v",
		sessionID, strings.ToLower(strings.TrimSpace(args.Op)), spec.Host, spec.Port, strings.TrimSpace(args.SSHAuthHandle) != "")

	if strings.TrimSpace(args.SSHAuthHandle) != "" {
		consumed, authErr := consumeSSHAuthHandle(args.SSHAuthHandle)
		if authErr != nil {
			writeJSON(buildErrorResponse(reqID, -32603, authErr.Error()))
			return
		}
		defer consumed.Wipe()
		if spec.Username == "" && consumed.Username != "" {
			spec.Username = consumed.Username
		}
		spec.Password = consumed.Password
		spec.PrivateKeyPEM = consumed.PrivateKey
		spec.Passphrase = consumed.Passphrase
		spec.CredentialID = consumed.CredentialID
		spec.VersionID = consumed.VersionID
		if consumed.Password != "" {
			spec.RedactionValues = append(spec.RedactionValues, consumed.Password)
		}
	}
	wipeJumpHops, jumpAuthErr := consumeSSHJumpHopHandles(&spec)
	if jumpAuthErr != nil {
		writeJSON(buildErrorResponse(reqID, -32603, jumpAuthErr.Error()))
		return
	}
	defer wipeJumpHops()

	execCtx, cancelExec, timeout := toolDeadline(ctx, call.gatewayTimeoutMS)
	defer releaseToolDeadline(execCtx, cancelExec)

	res, sftpErr := runSSHSFTP(execCtx, spec, args)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, sftpErr, writeJSON) {
		return
	}
	if execCtx.Err() != nil {
		writeJSON(buildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	writeSessionCommandAudit(sessionID, fmt.Sprintf("sftp op=%s host=%s port=%d path=%s",
		strings.ToLower(strings.TrimSpace(args.Op)), spec.Host, spec.Port, strings.TrimSpace(args.Path)), sftpErr)
	if sftpErr != nil {
		writeJSON(buildToolErrorResponse(reqID, sftpErr.Error()))
		return
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		writeJSON(buildErrorResponse(reqID, -32603, "sftp_result_encode_failed"))
		return
	}
	writeJSON(buildSuccessResponse(reqID, string(encoded)))
}

// handleToolSSHPoolEvict is a Gateway-internal control tool that immediately
// closes and removes matching idle pooled SSH connections on this Agent.
func (gw *Gateway) handleToolSSHPoolEvict(call toolInvocation) {
	var args api.SSHPoolEvictParams
	if err := json.Unmarshal(call.args, &args); err != nil {
		call.writeJSON(buildErrorResponse(call.reqID, -32602, "invalid SSH pool evict arguments"))
		return
	}
	filter := sshPoolEvictFilter{
		SessionID:    args.SessionID,
		CredentialID: args.CredentialID,
		Host:         args.Host,
		All:          args.All,
	}
	if filter.empty() {
		call.writeJSON(buildErrorResponse(call.reqID, -32602, "at least one of session_id, credential_id, host, or all=true is required"))
		return
	}
	evicted := defaultSSHPool.Evict(filter)
	encoded, _ := json.Marshal(map[string]any{
		"ok":      true,
		"evicted": evicted,
	})
	call.writeJSON(buildSuccessResponse(call.reqID, string(encoded)))
}
