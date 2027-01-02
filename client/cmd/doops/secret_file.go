package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

// writeSecretOutFile atomically writes secret lines to path with mode 0600,
// refusing symlinks and directories.
func writeSecretOutFile(path string, secretLines []string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("--out-file path must not be empty")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve --out-file %q: %w", path, err)
	}
	if info, err := os.Lstat(absPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write secrets to symlink: %s", path)
		}
		if info.IsDir() {
			return fmt.Errorf("refusing to write secrets to directory: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat --out-file %q: %w", path, err)
	}
	dir := filepath.Dir(absPath)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write secrets through symlink parent directory: %s", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("parent path is not a directory: %s", dir)
		}
	} else if os.IsNotExist(err) {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return fmt.Errorf("create directory for --out-file: %w", mkErr)
		}
	} else {
		return fmt.Errorf("stat parent directory %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".doops-secret-*")
	if err != nil {
		return fmt.Errorf("create temp secret file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp secret file: %w", err)
	}
	content := strings.Join(secretLines, "\n") + "\n"
	if _, err := io.WriteString(tmp, content); err != nil {
		cleanup()
		return fmt.Errorf("write temp secret file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp secret file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp secret file: %w", err)
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("commit secret file: %w", err)
	}
	return nil
}

// isStdoutTerminal reports whether os.Stdout is connected to a TTY.
var isStdoutTerminal = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd()))
}

// emitAdminSecrets either writes secretLines to --out-file (0600, atomic,
// suppressing plaintext secrets from stdout) or prints them to stdout while
// emitting a strong warning on stderr when stdout is non-TTY and
// --allow-stdout-secret was not set.
func emitAdminSecrets(stdout, stderr io.Writer, outFile string, allowStdoutSecret bool, secretLines []string, warningLines []string) error {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(secretLines) == 0 {
		return nil
	}
	if strings.TrimSpace(outFile) != "" {
		if err := writeSecretOutFile(outFile, secretLines); err != nil {
			return err
		}
		_, err := fmt.Fprintf(stdout, "secret_file=%s\n", strings.TrimSpace(outFile))
		return err
	}
	if !allowStdoutSecret && !isStdoutTerminal() {
		fmt.Fprintln(stderr, "warning: printing secret to non-TTY stdout; use --out-file <path> (0600) or pass --allow-stdout-secret explicitly")
	}
	for _, line := range secretLines {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	for _, line := range warningLines {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	return nil
}
