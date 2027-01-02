//go:build !linux && !darwin

package agentserver

import "errors"

func ExchangeWorkspaceDirectories(_, _ string) error {
	return errors.New("atomic workspace replacement is unsupported on this platform")
}
