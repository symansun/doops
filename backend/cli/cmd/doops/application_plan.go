package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const applicationPlanMaxBytes = 64000

// Keep the reviewed object intact. The Gateway validates its fields and target.
func readAskApplicationPlan(flags *flag.FlagSet, files []string, apply bool) (json.RawMessage, error) {
	if len(files) == 0 {
		// flag.Parse stops at the first positional argument. Never send a
		// misplaced plan flag as part of an ordinary apply instruction.
		for _, arg := range flags.Args() {
			name, _, _ := strings.Cut(arg, "=")
			if name == "--application-plan" || name == "-application-plan" {
				return nil, errors.New("--application-plan cannot follow positional instructions")
			}
		}
		return nil, nil
	}
	if len(files) != 1 || !apply {
		return nil, errors.New("--application-plan requires --apply and exactly one file")
	}
	if flags.NArg() != 0 {
		return nil, errors.New("--application-plan cannot be combined with positional instructions")
	}
	var conflict string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "target", "session", "apply", "application-plan", "credential":
		default:
			conflict = f.Name
		}
	})
	if conflict != "" {
		return nil, fmt.Errorf("--application-plan cannot be combined with --%s", conflict)
	}

	file, err := os.Open(files[0])
	if err != nil {
		return nil, errors.New("cannot open --application-plan file")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, applicationPlanMaxBytes+1))
	if err != nil {
		return nil, errors.New("cannot read --application-plan file")
	}
	if len(raw) > applicationPlanMaxBytes {
		return nil, fmt.Errorf("--application-plan exceeds %d bytes", applicationPlanMaxBytes)
	}
	var object map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &object) != nil || len(object) == 0 {
		return nil, errors.New("--application-plan must contain one non-empty UTF-8 JSON object")
	}
	return raw, nil
}
