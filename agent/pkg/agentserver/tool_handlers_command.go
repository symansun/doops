package agentserver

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

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
	"github.com/user/doops/protocol/protocol"
)

func (gw *Gateway) HandleToolShell(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress, writePolicyDenial := call.Ctx, call.ReqID, call.Args, call.WriteJSON, call.SessionID, call.PushProgress, call.WritePolicyDenial
	var args api.ShellParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid shell arguments"))
		return
	}
	sudoUser := strings.TrimSpace(args.SudoUser)
	if sudoUser != "" && !ValidSudoUsername(sudoUser) {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid sudo_user"))
		return
	}
	if (sudoUser != "" || strings.TrimSpace(args.SudoAuthHandle) != "" || strings.TrimSpace(args.SudoCredentialRef) != "") && !args.Sudo {
		writeJSON(BuildErrorResponse(reqID, -32602, "sudo_user and sudo_credential_ref require sudo=true"))
		return
	}
	if args.Stdin != "" {
		if len(args.Stdin) > MaxToolStdinBytes {
			writeJSON(BuildErrorResponse(reqID, -32602, fmt.Sprintf("shell stdin exceeds %d bytes limit", MaxToolStdinBytes)))
			return
		}
		if args.Sudo {
			writeJSON(BuildErrorResponse(reqID, -32602, "shell_stdin_incompatible_with_sudo: shell stdin cannot be combined with sudo"))
			return
		}
	}

	var sudoPassword string
	if strings.TrimSpace(args.SudoAuthHandle) != "" {
		var authErr error
		sudoPassword, authErr = consumeSudoAuthHandle(args.SudoAuthHandle)
		if authErr != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, authErr.Error()))
			return
		}
		defer func() { sudoPassword = "" }()
	}

	log.Printf("🖥️  WS Exec: [%s] sudo=%v", sessionID, args.Sudo)

	// 放弃过度设计的 PTY Sentinel 模式，换用标准 os/exec Streaming
	execCtx, cancelExec, timeout := ToolDeadline(ctx, call.gatewayTimeoutMS)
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
		cmd, stdoutPipe, stderrPipe, err = ExecuteRawCommandWithStdin(execCtx, args.Command, args.Stdin)
	}
	if err != nil {
		if writePolicyDenial(err) {
			return
		}
		resultText := "Error starting command: " + err.Error()
		writeJSON(buildToolErrorResponse(reqID, resultText))
		return
	}

	rawOutput := ExtractBoolArg(argBytes, "raw_output")
	cmdErr := WaitCommandStreamsWithMode(execCtx, cmd, stdoutPipe, stderrPipe, pushProgress, true, rawOutput)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, cmdErr, writeJSON) {
		return
	}
	if errors.Is(cmdErr, ErrExecutionOutcomeUnknown) {
		log.Printf("⚠️  WS outcome unknown: [%s] %v", sessionID, cmdErr)
		writeJSON(BuildErrorResponse(reqID, -32603, cmdErr.Error()))
		return
	}
	if execCtx.Err() != nil {
		writeJSON(BuildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	writeSessionCommandAudit(sessionID, args.Command, CurrentCommandExit(cmdErr))

	if cmdErr != nil {
		finalText := fmt.Sprintf("Command failed with error: %v", cmdErr)
		writeJSON(buildToolErrorResponse(reqID, finalText))
	} else {
		writeJSON(BuildStreamedCommandSuccessResponse(reqID))
	}
}

func (gw *Gateway) HandleToolSSH(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress := call.Ctx, call.ReqID, call.Args, call.WriteJSON, call.SessionID, call.PushProgress
	var args api.SSHParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid SSH arguments"))
		return
	}
	log.Printf("🔐 WS SSH: [%s] host=%s port=%d options=%d remote_args=%d managed_auth=%v sudo=%v",
		sessionID, args.Host, args.Port, len(args.Options), len(args.Command), strings.TrimSpace(args.SSHAuthHandle) != "", args.Sudo)

	spec, remoteCmd, err := BuildSSHDialSpec(args)
	if err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	spec.RawOutput = ExtractBoolArg(argBytes, "raw_output")
	if len(args.Command) > 0 {
		var guardErr error
		if strings.TrimSpace(remoteCmd) != "" {
			guardErr = dispatcher.Check(remoteCmd)
		}
		if guardErr == nil && len(args.Command) == 1 && strings.TrimSpace(args.Command[0]) != "" {
			guardErr = dispatcher.Check(args.Command[0])
		}
		if guardErr != nil {
			if call.WritePolicyDenial != nil && call.WritePolicyDenial(guardErr) {
				return
			}
			writeJSON(BuildErrorResponse(reqID, -32003, guardErr.Error()))
			return
		}
	}
	if spec.SessionID == "" {
		spec.SessionID = sessionID
	}

	var consumed *consumedSSHAuth
	if strings.TrimSpace(args.SSHAuthHandle) != "" {
		consumed, err = consumeSSHAuthHandle(args.SSHAuthHandle)
		if err != nil {
			writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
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
			writeJSON(BuildErrorResponse(reqID, -32603, sudoErr.Error()))
			return
		}
		spec.SudoPassword = sudoPW
		defer func() { spec.SudoPassword = "" }()
		spec.RedactionValues = append(spec.RedactionValues, sudoPW)
	}
	wipeJumpHops, jumpAuthErr := consumeSSHJumpHopHandles(&spec)
	if jumpAuthErr != nil {
		writeJSON(BuildErrorResponse(reqID, -32603, jumpAuthErr.Error()))
		return
	}
	defer wipeJumpHops()

	execCtx, cancelExec, timeout := ToolDeadline(ctx, call.gatewayTimeoutMS)
	defer releaseToolDeadline(execCtx, cancelExec)

	exitCode, preExec, cmdErr := RunNativeSSHExec(execCtx, spec, remoteCmd, pushProgress, pushProgress)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, cmdErr, writeJSON) {
		return
	}
	if errors.Is(cmdErr, ErrExecutionOutcomeUnknown) {
		log.Printf("⚠️  WS outcome unknown: [%s] %v", sessionID, cmdErr)
		writeJSON(BuildErrorResponse(reqID, -32603, cmdErr.Error()))
		return
	}
	if execCtx.Err() != nil {
		writeJSON(BuildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	writeSessionCommandAudit(sessionID, SshAuditSummary(args), cmdErr)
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
		writeJSON(BuildStreamedCommandSuccessResponse(reqID))
	}
}

func (gw *Gateway) handleToolBackground(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID, pushProgress, writePolicyDenial := call.Ctx, call.ReqID, call.Args, call.WriteJSON, call.SessionID, call.PushProgress, call.WritePolicyDenial
	var args api.BgExecParams
	json.Unmarshal(argBytes, &args)
	log.Printf("🚀 WS doops_bg: [%s]", sessionID)
	if ctx.Err() != nil {
		writeJSON(BuildErrorResponse(reqID, -32007, "operation canceled"))
		return
	}
	task, err := gw.SubmitBgTask(sessionID, args.Command, args.LogPath)
	if err != nil {
		if writePolicyDenial(err) {
			return
		}
		writeJSON(BuildErrorResponse(reqID, -32603, "Task failed: "+err.Error()))
		return
	}
	defer task.cancel()
	stopCancellation := context.AfterFunc(ctx, task.cancel)
	defer stopCancellation()
	pushProgress(rawNotification(fmt.Sprintf("Task submitted.\nTaskID: %s\nPID: %d\nLog: %s\n", task.TaskID, task.PID, task.LogPath)))
	logReader, logErr := os.Open(task.LogPath)
	if logErr != nil {
		task.cancel()
		<-task.DoneField
	} else {
		defer logReader.Close()
		buffer := make([]byte, 32<<10)
		pendingText := make([]byte, 0, 32<<10)
		bgRedactMode := protocol.StreamRedactionFull
		if ExtractBoolArg(argBytes, "raw_output") {
			bgRedactMode = protocol.StreamRedactionHighConfidence
		}
		bgRedactor := protocol.NewStreamSecretRedactor(bgRedactMode, nil, func(text string) {
			pushProgress(rawNotification(text))
		})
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
				_, _ = bgRedactor.Write(pendingText[:complete])
				pendingText = append(pendingText[:0], pendingText[complete:]...)
			}
			if final {
				_ = bgRedactor.Flush()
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
				<-task.DoneField
				break
			}
			select {
			case <-ticker.C:
			case <-task.DoneField:
				logErr = readLog()
				break streamLogs
			case <-ctx.Done():
				task.cancel()
				<-task.DoneField
				logErr = readLog()
				break streamLogs
			}
		}
		publishLog(nil, true)
	}
	if errors.Is(task.Err, ErrExecutionOutcomeUnknown) {
		writeJSON(BuildErrorResponse(reqID, -32603, task.Err.Error()))
	} else if ctx.Err() != nil {
		writeJSON(BuildErrorResponse(reqID, -32007, "operation canceled"))
	} else if logErr != nil {
		writeJSON(buildToolErrorResponse(reqID, "background_log_unavailable"))
	} else if task.Err != nil {
		writeJSON(buildToolErrorResponse(reqID, fmt.Sprintf("Task failed.\nTaskID: %s\nExitCode: %d", task.TaskID, task.ExitCode)))
	} else {
		writeJSON(BuildSuccessResponse(reqID, fmt.Sprintf("Task complete.\nTaskID: %s\nExitCode: %d", task.TaskID, task.ExitCode)))
	}
}

func (gw *Gateway) handleToolTaskStatus(call ToolInvocation) {
	reqID, argBytes, writeJSON := call.ReqID, call.Args, call.WriteJSON
	var args api.TaskStatusParams
	json.Unmarshal(argBytes, &args)
	info, err := gw.GetTaskStatus(args.TaskID, args.Lines)
	if err != nil {
		writeJSON(BuildErrorResponse(reqID, -32603, err.Error()))
	} else {
		resultText := fmt.Sprintf("TaskID: %s\nPID: %d\nStatus: %s\nExitCode: %d\nLog: %s\n---\n%s",
			info.TaskID, info.PID, info.Status, info.ExitCode, info.LogPath, info.LogTail)
		writeJSON(BuildSuccessResponse(reqID, resultText))
	}
}

// handleToolSSHSFTP runs read-only SFTP v3 operations (list, stat, read) over
// the converged pure-Go SSH engine.
func (gw *Gateway) handleToolSSHSFTP(call ToolInvocation) {
	ctx, reqID, argBytes, writeJSON, sessionID := call.Ctx, call.ReqID, call.Args, call.WriteJSON, call.SessionID
	var args api.SSHSFTPParams
	if err := json.Unmarshal(argBytes, &args); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, "invalid SSH SFTP arguments"))
		return
	}
	if _, err := ValidateSSHSFTPRequest(args); err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
		return
	}
	spec, err := buildSSHSFTPDialSpec(args)
	if err != nil {
		writeJSON(BuildErrorResponse(reqID, -32602, err.Error()))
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
			writeJSON(BuildErrorResponse(reqID, -32603, authErr.Error()))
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
		writeJSON(BuildErrorResponse(reqID, -32603, jumpAuthErr.Error()))
		return
	}
	defer wipeJumpHops()

	execCtx, cancelExec, timeout := ToolDeadline(ctx, call.gatewayTimeoutMS)
	defer releaseToolDeadline(execCtx, cancelExec)

	res, sftpErr := RunSSHSFTP(execCtx, spec, args)
	if replyToolTimeout(reqID, ctx, execCtx, timeout, sftpErr, writeJSON) {
		return
	}
	if execCtx.Err() != nil {
		writeJSON(BuildErrorResponse(reqID, -32007, "operation canceled"))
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
		writeJSON(BuildErrorResponse(reqID, -32603, "sftp_result_encode_failed"))
		return
	}
	writeJSON(BuildSuccessResponse(reqID, string(encoded)))
}

// handleToolSSHPoolEvict is a Gateway-internal control tool that immediately
// closes and removes matching idle pooled SSH connections on this Agent.
func (gw *Gateway) handleToolSSHPoolEvict(call ToolInvocation) {
	var args api.SSHPoolEvictParams
	if err := json.Unmarshal(call.Args, &args); err != nil {
		call.WriteJSON(BuildErrorResponse(call.ReqID, -32602, "invalid SSH pool evict arguments"))
		return
	}
	filter := sshPoolEvictFilter{
		SessionID:    args.SessionID,
		CredentialID: args.CredentialID,
		Host:         args.Host,
		All:          args.All,
	}
	if filter.empty() {
		call.WriteJSON(BuildErrorResponse(call.ReqID, -32602, "at least one of session_id, credential_id, host, or all=true is required"))
		return
	}
	evicted := defaultSSHPool.Evict(filter)
	encoded, _ := json.Marshal(map[string]any{
		"ok":      true,
		"evicted": evicted,
	})
	call.WriteJSON(BuildSuccessResponse(call.ReqID, string(encoded)))
}
