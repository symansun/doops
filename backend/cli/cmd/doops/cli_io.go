package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	maxAuthHTTPResponseBytes   = 1 << 20  // 1 MiB
	maxTargetHTTPResponseBytes = 8 << 20  // 8 MiB
	maxAdminHTTPResponseBytes  = 8 << 20  // 8 MiB
	maxWSErrorBodyBytes        = 64 << 10 // 64 KiB
	maxWSReadLimitBytes        = 64 << 20 // 64 MiB
	maxCLIWriteFileBytes       = 64 << 20 // 64 MiB
	maxCapturedOutputBytes     = 32 << 20 // 32 MiB
)

// silentExitError instructs main to exit with code without printing an extra
// "Error: ..." line (used e.g. when --json already emitted a structured error
// response on stdout).
type silentExitError struct {
	code int
}

func (e *silentExitError) Error() string {
	return ""
}

// exitCodeError carries an explicit process exit code while still printing
// the underlying error to stderr.
type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *exitCodeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// writeCLIError prints err to stderr (unless silentExitError) and returns the
// process exit code. Errors never write to stdout so JSON/pipes stay intact.
func writeCLIError(err error) int {
	if err == nil {
		return 0
	}
	var silent *silentExitError
	if errors.As(err, &silent) {
		if silent.code == 0 {
			return 1
		}
		return silent.code
	}
	var detached *detachedExitError
	if errors.As(err, &detached) {
		return detached.code
	}
	code := 1
	var coded *exitCodeError
	if errors.As(err, &coded) && coded.code != 0 {
		code = coded.code
	}
	msg := strings.TrimSpace(err.Error())
	if msg != "" {
		if strings.HasPrefix(msg, "Error:") {
			fmt.Fprintln(os.Stderr, msg)
		} else {
			fmt.Fprintf(os.Stderr, "Error: %s\n", msg)
		}
	}
	return code
}

// parseFlagSetWithHelp parses flags with flag.ContinueOnError so that:
//   - explicit -h / --help writes usage to helpOut (typically os.Stdout) and returns (true, nil);
//   - parse errors write diagnostics to os.Stderr and return (false, exitCodeError{code: 2}).
func parseFlagSetWithHelp(fs *flag.FlagSet, args []string, helpOut io.Writer) (bool, error) {
	if helpOut == nil {
		helpOut = os.Stdout
	}
	var helpBuf strings.Builder
	fs.SetOutput(&helpBuf)
	err := fs.Parse(args)
	if err == nil {
		return false, nil
	}
	if errors.Is(err, flag.ErrHelp) {
		if helpBuf.Len() > 0 {
			_, _ = io.WriteString(helpOut, helpBuf.String())
		} else if fs.Usage != nil {
			fs.SetOutput(helpOut)
			fs.Usage()
		}
		return true, nil
	}
	if helpBuf.Len() > 0 {
		_, _ = io.WriteString(os.Stderr, helpBuf.String())
		return false, &silentExitError{code: 2}
	}
	return false, &exitCodeError{code: 2, err: err}
}

// scrubLocalToken redacts the caller's Gateway bearer token from any output or
// error text. Very short synthetic tokens (< 8 chars) are skipped so tiny test
// strings cannot corrupt arbitrary text.
func scrubLocalToken(text, token string) string {
	token = strings.TrimSpace(token)
	if len(token) < 8 || text == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[REDACTED]")
}

func readLimitedBody(r io.Reader, maxBytes int64, label string) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", label, maxBytes)
	}
	return data, nil
}
