package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// localSudoBinary names the executable used by executeRawSudoCommand.
// Tests override it within the package to exercise sudo prompt/stdin flows
// without requiring host root privileges.
var localSudoBinary = "sudo"

func validSudoUsername(username string) bool {
	if username == "" || len(username) > 64 {
		return false
	}
	for i := 0; i < len(username); i++ {
		c := username[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func generateSudoPromptMarker() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate sudo prompt marker: %w", err)
	}
	return "__DOOPS_SUDO_PROMPT_" + hex.EncodeToString(raw[:]) + "__", nil
}

func buildSSHSudoCommand(remoteCmd, sudoUser, promptMarker string, hasPassword bool) string {
	parts := []string{"sudo"}
	if hasPassword {
		parts = append(parts, "-S", "-p", shellQuote(promptMarker))
	} else {
		parts = append(parts, "-n")
	}
	if strings.TrimSpace(sudoUser) != "" {
		parts = append(parts, "-u", shellQuote(strings.TrimSpace(sudoUser)))
	}
	parts = append(parts, "--", remoteCmd)
	return strings.Join(parts, " ")
}

func buildLocalSudoArgs(bashPath string, bashArgs []string, sudoUser, promptMarker string, hasPassword bool) []string {
	args := make([]string, 0, 6+len(bashArgs))
	if hasPassword {
		args = append(args, "-S", "-p", promptMarker)
	} else {
		args = append(args, "-n")
	}
	if strings.TrimSpace(sudoUser) != "" {
		args = append(args, "-u", strings.TrimSpace(sudoUser))
	}
	args = append(args, "--", bashPath)
	args = append(args, bashArgs...)
	return args
}

func readRuntimeOpaqueKV(handle string) (map[string]string, string, string, error) {
	handle = strings.TrimSpace(handle)
	if !validRuntimeOpaqueEnvPath(handle) {
		return nil, "", "", errors.New("ssh_auth_handle_invalid")
	}
	runtimeOpaqueContexts.Lock()
	rec, ok := runtimeOpaqueContexts.byPath[handle]
	if ok {
		delete(runtimeOpaqueContexts.byPath, handle)
	}
	runtimeOpaqueContexts.Unlock()
	if !ok || rec == nil {
		return nil, "", "", errors.New("ssh_auth_handle_not_found")
	}
	defer shredRuntimeOpaqueDir(rec.FilePath, rec.Dir)

	raw, err := os.ReadFile(rec.FilePath)
	if err != nil {
		return nil, "", "", errors.New("ssh_auth_handle_unavailable")
	}
	defer clear(raw)

	var kv map[string]string
	if err := json.Unmarshal(raw, &kv); err != nil {
		return nil, "", "", errors.New("ssh_auth_payload_invalid")
	}
	return kv, strings.TrimSpace(rec.CredentialID), strings.TrimSpace(rec.VersionID), nil
}

func lookupOpaqueKV(kv map[string]string, keys ...string) string {
	for _, want := range keys {
		if v := kv[want]; v != "" {
			return v
		}
	}
	for _, want := range keys {
		for k, v := range kv {
			if strings.EqualFold(k, want) && v != "" {
				return v
			}
		}
	}
	return ""
}

// consumeSudoAuthHandle reads and shreds a Gateway-materialized runtime-opaque
// credential file for sudo elevation without disturbing SSH login credentials.
func consumeSudoAuthHandle(handle string) (string, error) {
	kv, _, _, err := readRuntimeOpaqueKV(handle)
	if err != nil {
		return "", err
	}
	pw := lookupOpaqueKV(kv, "sudo_password", "SUDO_PASS", "SUDO_PASSWORD", "password", "SSH_PASS", "PASS")
	if pw == "" {
		return "", errors.New("sudo_auth_material_missing: credential must contain sudo_password/SUDO_PASS or password/SSH_PASS")
	}
	return pw, nil
}

func prepareManagedCredentialSudoAuth(
	h *GatewayHub,
	ctx context.Context,
	auth TokenAuth,
	cluster, instance, sessionID, credRef string,
) (*preparedSSHAuth, error) {
	if h == nil || h.runtimeStore == nil {
		return nil, errors.New("ssh_auth_unavailable")
	}
	return h.prepareManagedCredentialSSHAuth(ctx, auth, cluster, instance, sessionID, sshLoginResolveRequest{
		CredentialRef: strings.TrimSpace(credRef),
	})
}

func compileRedactionSecrets(secrets []string) [][]byte {
	var compiled [][]byte
	for _, s := range secrets {
		if len(s) >= 4 {
			compiled = append(compiled, []byte(s))
		}
	}
	return compiled
}

func redactSecretBytes(p []byte, secrets [][]byte) []byte {
	if len(p) == 0 {
		return nil
	}
	out := append([]byte(nil), p...)
	for _, sec := range secrets {
		out = bytes.ReplaceAll(out, sec, []byte("[REDACTED]"))
	}
	return out
}

func trailingPrefixMatchLen(buf, marker []byte) int {
	maxCheck := len(marker) - 1
	if len(buf) < maxCheck {
		maxCheck = len(buf)
	}
	for n := maxCheck; n > 0; n-- {
		if bytes.Equal(buf[len(buf)-n:], marker[:n]) {
			return n
		}
	}
	return 0
}

// sudoPromptInterceptor watches a byte stream for an exact per-call prompt
// marker across arbitrary chunk boundaries, strips the marker from forwarded
// output, and invokes onPrompt only when the marker is observed.
type sudoPromptInterceptor struct {
	mu         sync.Mutex
	marker     []byte
	buf        []byte
	onPrompt   func()
	downstream io.Writer
	promptSeen bool
}

func newSudoPromptInterceptor(marker string, downstream io.Writer, onPrompt func()) *sudoPromptInterceptor {
	return &sudoPromptInterceptor{
		marker:     []byte(marker),
		downstream: downstream,
		onPrompt:   onPrompt,
	}
}

func (w *sudoPromptInterceptor) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	w.buf = append(w.buf, p...)
	var toEmit []byte
	triggerPrompt := false
	for {
		idx := bytes.Index(w.buf, w.marker)
		if idx < 0 {
			break
		}
		toEmit = append(toEmit, w.buf[:idx]...)
		w.buf = append(w.buf[:0], w.buf[idx+len(w.marker):]...)
		w.promptSeen = true
		triggerPrompt = true
	}
	keep := trailingPrefixMatchLen(w.buf, w.marker)
	emitLen := len(w.buf) - keep
	if emitLen > 0 {
		toEmit = append(toEmit, w.buf[:emitLen]...)
		w.buf = append(w.buf[:0], w.buf[emitLen:]...)
	}
	w.mu.Unlock()

	if len(toEmit) > 0 && w.downstream != nil {
		if _, err := w.downstream.Write(toEmit); err != nil {
			return len(p), err
		}
	}
	if triggerPrompt && w.onPrompt != nil {
		w.onPrompt()
	}
	return len(p), nil
}

func (w *sudoPromptInterceptor) Flush() error {
	w.mu.Lock()
	rem := append([]byte(nil), w.buf...)
	w.buf = nil
	w.mu.Unlock()
	if len(rem) > 0 && w.downstream != nil {
		_, err := w.downstream.Write(rem)
		return err
	}
	return nil
}

func (w *sudoPromptInterceptor) PromptSeen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.promptSeen
}

// sudoPromptPipeReader intercepts raw Read chunks from a local stderr pipe
// before line-buffered streaming runs, avoiding deadlocks on newline-free sudo
// prompts while stripping the prompt marker and redacting password bytes.
type sudoPromptPipeReader struct {
	src         io.ReadCloser
	secrets     [][]byte
	outBuf      bytes.Buffer
	interceptor *sudoPromptInterceptor
	eof         bool
	tmp         []byte
}

type sudoRedactingBufferWriter struct {
	dst     *bytes.Buffer
	secrets [][]byte
}

func (w *sudoRedactingBufferWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	_, err := w.dst.Write(redactSecretBytes(p, w.secrets))
	return len(p), err
}

func newSudoPromptPipeReader(src io.ReadCloser, marker string, secrets []string, onPrompt func()) io.ReadCloser {
	compiled := compileRedactionSecrets(secrets)
	r := &sudoPromptPipeReader{
		src:     src,
		secrets: compiled,
		tmp:     make([]byte, 4096),
	}
	r.interceptor = newSudoPromptInterceptor(marker, &sudoRedactingBufferWriter{dst: &r.outBuf, secrets: compiled}, onPrompt)
	return r
}

func (r *sudoPromptPipeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.outBuf.Len() == 0 {
		if r.eof {
			return 0, io.EOF
		}
		n, err := r.src.Read(r.tmp)
		if n > 0 {
			_, _ = r.interceptor.Write(r.tmp[:n])
		}
		if err != nil {
			_ = r.interceptor.Flush()
			r.eof = true
			if r.outBuf.Len() > 0 {
				break
			}
			return 0, err
		}
	}
	return r.outBuf.Read(p)
}

func (r *sudoPromptPipeReader) Close() error {
	return r.src.Close()
}

type redactingReadCloser struct {
	src     io.ReadCloser
	secrets [][]byte
	outBuf  bytes.Buffer
	eof     bool
	tmp     []byte
}

func newRedactingReadCloser(src io.ReadCloser, secrets []string) io.ReadCloser {
	compiled := compileRedactionSecrets(secrets)
	if len(compiled) == 0 {
		return src
	}
	return &redactingReadCloser{src: src, secrets: compiled, tmp: make([]byte, 4096)}
}

func (r *redactingReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.outBuf.Len() == 0 {
		if r.eof {
			return 0, io.EOF
		}
		n, err := r.src.Read(r.tmp)
		if n > 0 {
			_, _ = r.outBuf.Write(redactSecretBytes(r.tmp[:n], r.secrets))
		}
		if err != nil {
			r.eof = true
			if r.outBuf.Len() > 0 {
				break
			}
			return 0, err
		}
	}
	return r.outBuf.Read(p)
}

func (r *redactingReadCloser) Close() error {
	return r.src.Close()
}

func sudoRequiresTTY(stderrText string) bool {
	lower := strings.ToLower(stderrText)
	return strings.Contains(lower, "must have a tty") || strings.Contains(lower, "a terminal is required")
}
