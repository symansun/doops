package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/user/doops/agent/pkg/dispatcher"
)

func main() {
	cwd, _ := os.Getwd()
	var cmd *exec.Cmd
	var err error
	requireSocket := os.Getenv(dispatcher.GuardSocketRequiredEnv) == "1"
	switch {
	case len(os.Args) == 3 && os.Args[1] == "-c":
		if resp, ok := dispatcher.QueryGuardSocketCheck(dispatcher.GuardSocketRequest{
			Kind:    "shell",
			Command: os.Args[2],
			CWD:     cwd,
		}); ok {
			if !resp.Allowed {
				err = fmt.Errorf("%s", resp.Error)
			} else {
				cmd = exec.Command("/bin/bash", "-lc", os.Args[2])
			}
		} else if requireSocket {
			err = fmt.Errorf("blocked_command(guard_policy_unavailable): next: retry once doops-agent guard socket is ready")
		} else if blocked := dispatcher.CheckAgentSelfInstallCommand(os.Args[2], cwd); blocked != nil {
			err = blocked
		} else {
			confirmed := dispatcher.IsAgentSelfInstallConfirmedForCWD(cwd)
			if checkErr := dispatcher.CheckCommandWithContext(os.Args[2], cwd, "", "", confirmed); checkErr != nil {
				err = checkErr
			} else {
				cmd = exec.Command("/bin/bash", "-lc", os.Args[2])
			}
		}
	case len(os.Args) >= 3 && os.Args[1] == "--argv":
		if resp, ok := dispatcher.QueryGuardSocketCheck(dispatcher.GuardSocketRequest{
			Kind: "argv",
			Argv: os.Args[2:],
			CWD:  cwd,
		}); ok {
			if !resp.Allowed {
				err = fmt.Errorf("%s", resp.Error)
			} else {
				cmd = exec.CommandContext(context.Background(), os.Args[2], os.Args[3:]...)
			}
		} else if requireSocket {
			err = fmt.Errorf("blocked_command(guard_policy_unavailable): next: retry once doops-agent guard socket is ready")
		} else if blocked := dispatcher.CheckAgentSelfInstallArgv(cwd, os.Args[2], os.Args[3:]...); blocked != nil {
			err = blocked
		} else {
			confirmed := dispatcher.IsAgentSelfInstallConfirmedForCWD(cwd)
			if checkErr := dispatcher.CheckArgvWithContext(os.Args[2], os.Args[3:], cwd, "", "", confirmed); checkErr != nil {
				err = checkErr
			} else {
				cmd = exec.CommandContext(context.Background(), os.Args[2], os.Args[3:]...)
			}
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: doops-shell -c command | --argv program [arg ...]")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if cmd.Err != nil {
		fmt.Fprintln(os.Stderr, cmd.Err)
		os.Exit(1)
	}
	for _, key := range []string{"DO_AGENT_MUTATION_AUTHORITY_SECRET", "DO_AGENT_MUTATION_AUTHORITY_TOKEN"} {
		if err := os.Unsetenv(key); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if err := syscall.Exec(cmd.Path, cmd.Args, os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
