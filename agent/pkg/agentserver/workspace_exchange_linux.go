package agentserver

import "golang.org/x/sys/unix"

func ExchangeWorkspaceDirectories(source, destination string) error {
	return unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, destination, unix.RENAME_EXCHANGE)
}
