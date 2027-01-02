package main

import (
	"flag"
	"fmt"
	"strings"
)

// hasExplicitDoubleDash reports whether rawArgs terminated flag parsing with an
// explicit "--" immediately preceding positionalArgs.
func hasExplicitDoubleDash(rawArgs, positionalArgs []string) bool {
	sepIdx := len(rawArgs) - len(positionalArgs) - 1
	return sepIdx >= 0 && sepIdx < len(rawArgs) && rawArgs[sepIdx] == "--"
}

// registeredFlagNames returns the set of flag names defined on fs.
func registeredFlagNames(fs *flag.FlagSet) map[string]bool {
	names := make(map[string]bool)
	if fs == nil {
		return names
	}
	fs.VisitAll(func(f *flag.Flag) {
		names[f.Name] = true
	})
	return names
}

// checkTrailingFlags fails closed (exit 2) when Go's flag.FlagSet stopped at a
// positional argument and swallowed a DoOps CLI flag that came afterward.
//
// For commands that pass remote shell argv (exec/ssh), explicit "--" disables
// this check (everything after "--" belongs to the remote command), and only
// double-dash "--<flag>" forms plus "-session" are matched so single-dash
// remote flags (e.g. "find -user root" or "ls -l") are never false-positived.
//
// For natural-language/query commands (ask/search/web), both "-<flag>" and
// "--<flag>" forms of any flag registered on fs are rejected when placed after
// positional text (unless preceded by "--").
func checkTrailingFlags(cmd string, rawArgs []string, fs *flag.FlagSet, remoteArgvCommand bool, ownFlags map[string]bool) error {
	posArgs := fs.Args()
	if len(posArgs) == 0 || hasExplicitDoubleDash(rawArgs, posArgs) {
		return nil
	}
	if ownFlags == nil {
		ownFlags = registeredFlagNames(fs)
	}
	for _, arg := range posArgs {
		if arg == "--" {
			// Anything after an in-line "--" belongs to downstream argv.
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		nameToken, _, _ := strings.Cut(arg, "=")
		var name string
		if strings.HasPrefix(nameToken, "--") {
			name = strings.TrimPrefix(nameToken, "--")
		} else if !remoteArgvCommand {
			name = strings.TrimPrefix(nameToken, "-")
		} else if nameToken == "-session" {
			name = "session"
		} else {
			continue
		}
		if name == "" || !ownFlags[name] {
			continue
		}
		hint := fmt.Sprintf("doops %s --target <t> %s ...", cmd, nameToken)
		if remoteArgvCommand {
			hint = fmt.Sprintf("doops %s --target <t> %s -- <cmd>", cmd, nameToken)
		}
		return &exitCodeError{
			code: 2,
			err: fmt.Errorf(
				"%s",
				withNext(
					fmt.Sprintf("flag %s placed after positional arguments; Go flags must precede positional arguments (or use \"--\" to pass remote flags)", nameToken),
					hint,
				),
			),
		}
	}
	return nil
}
