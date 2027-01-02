package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// Help must print usage without a session or config so callers can discover flags.
func TestSubcommandHelpWorksWithoutSessionOrConfig(t *testing.T) {
	configErr := errors.New("no config")
	cases := []struct {
		name string
		run  func(*bytes.Buffer) error
		want string
	}{
		{"image", func(out *bytes.Buffer) error { return runImageCommand([]string{"-h"}, "", nil, configErr, out) }, "image build|copy"},
		{"registry", func(out *bytes.Buffer) error { return runRegistryCommand([]string{"-h"}, "", nil, configErr, out) }, "registry sync"},
		{"asset", func(out *bytes.Buffer) error { return runAssetCommand([]string{"-h"}, nil, configErr, out) }, "asset system"},
		{"asset system", func(out *bytes.Buffer) error { return runAssetCommand([]string{"system", "-h"}, nil, configErr, out) }, "website-remove"},
		{"asset catalog", func(out *bytes.Buffer) error { return runAssetCommand([]string{"catalog", "-h"}, nil, configErr, out) }, "asset catalog"},
		{"monitor", func(out *bytes.Buffer) error { return runMonitorCommand([]string{"-h"}, nil, configErr, out) }, "monitor runs"},
		{"monitor runs", func(out *bytes.Buffer) error { return runMonitorCommand([]string{"runs", "-h"}, nil, configErr, out) }, "runs trigger"},
		{"monitor schedule", func(out *bytes.Buffer) error {
			return runMonitorCommand([]string{"schedule", "-h"}, nil, configErr, out)
		}, "schedule toggle"},
		{"monitor rule", func(out *bytes.Buffer) error { return runMonitorCommand([]string{"rule", "-h"}, nil, configErr, out) }, "rule delete"},
		{"export", func(out *bytes.Buffer) error { return runStateExportCommand([]string{"-h"}, nil, configErr, out) }, "doops export"},
		{"diff", func(out *bytes.Buffer) error { return runStateApplyCommand([]string{"-h"}, nil, configErr, out, true) }, "doops diff"},
		{"apply", func(out *bytes.Buffer) error { return runStateApplyCommand([]string{"-h"}, nil, configErr, out, false) }, "doops apply"},
		{"machines", func(out *bytes.Buffer) error { return runMachines([]string{"help"}, nil, configErr, out) }, "machines delete"},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		if err := tc.run(&out); err != nil {
			t.Fatalf("%s -h returned error: %v", tc.name, err)
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%s -h output missing %q: %s", tc.name, tc.want, out.String())
		}
	}
}

func TestBuildK8SRequestReportsHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"get", "--help"}} {
		if _, err := buildK8SRequest(args); !errors.Is(err, errK8SHelp) {
			t.Fatalf("args %v: expected errK8SHelp, got %v", args, err)
		}
	}
	if strings.Contains(k8sUsage, "--confirm") {
		t.Fatal("k8s usage must not advertise the removed --confirm flag")
	}
}
