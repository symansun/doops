package agentserver

import (
	"errors"
	"os"
	"runtime/debug"
	"testing"
)

func TestResolveAgentMemoryLimit(t *testing.T) {
	const mib = int64(1024 * 1024)
	const gib = int64(1024) * mib
	pct80 := func(n int64) int64 { return int64(float64(n) * 0.80) }

	makeGetenv := func(values map[string]string) func(string) string {
		return func(key string) string {
			return values[key]
		}
	}
	makeReadFile := func(files map[string]string) func(string) ([]byte, error) {
		return func(path string) ([]byte, error) {
			content, ok := files[path]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(content), nil
		}
	}

	t.Run("explicit GOMEMLIMIT skips auto limit", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(map[string]string{
				"GOMEMLIMIT":        "512MiB",
				agentMemoryLimitEnv: "256",
			}),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath: "1073741824\n",
			}),
		)
		if ok || limit != 0 || source != "env:GOMEMLIMIT" {
			t.Fatalf("got (%d, %q, %v), want (0, %q, false)", limit, source, ok, "env:GOMEMLIMIT")
		}
	})

	t.Run("DOOPS_MEMORY_LIMIT_MIB valid overrides cgroup", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(map[string]string{agentMemoryLimitEnv: "256"}),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath: "2147483648\n",
			}),
		)
		if !ok || limit != 256*mib || source != "env:DOOPS_MEMORY_LIMIT_MIB" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, 256*mib, "env:DOOPS_MEMORY_LIMIT_MIB")
		}
	})

	t.Run("DOOPS_MEMORY_LIMIT_MIB accepts 64 MiB boundary", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(map[string]string{agentMemoryLimitEnv: "64"}),
			makeReadFile(nil),
		)
		if !ok || limit != 64*mib || source != "env:DOOPS_MEMORY_LIMIT_MIB" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, 64*mib, "env:DOOPS_MEMORY_LIMIT_MIB")
		}
	})

	t.Run("DOOPS_MEMORY_LIMIT_MIB invalid or below 64 falls back to cgroup", func(t *testing.T) {
		for _, bad := range []string{"0", "-128", "63", "abc", "512MiB", "99999999999999999999999"} {
			limit, source, ok := resolveAgentMemoryLimit(
				makeGetenv(map[string]string{agentMemoryLimitEnv: bad}),
				makeReadFile(map[string]string{
					cgroupV2MemoryMaxPath: "1073741824\n", // 1 GiB -> 80% = 819.2 MiB
				}),
			)
			want := pct80(gib)
			if !ok || limit != want || source != "cgroup-v2" {
				t.Fatalf("override=%q: got (%d, %q, %v), want (%d, %q, true)", bad, limit, source, ok, want, "cgroup-v2")
			}
		}
	})

	t.Run("cgroup v2 finite value applies 80 percent", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath: "2147483648\n", // 2 GiB
			}),
		)
		want := pct80(2 * gib)
		if !ok || limit != want || source != "cgroup-v2" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, want, "cgroup-v2")
		}
	})

	t.Run("cgroup v2 max falls back to cgroup v1 finite", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath:   "max\n",
				cgroupV1MemoryLimitPath: "536870912\n", // 512 MiB -> 80% = 409.6 MiB
			}),
		)
		want := pct80(512 * mib)
		if !ok || limit != want || source != "cgroup-v1" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, want, "cgroup-v1")
		}
	})

	t.Run("cgroup v1 sentinel value ignored", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath:   "max\n",
				cgroupV1MemoryLimitPath: "9223372036854771712\n", // Linux unlimited sentinel >= 1<<50
			}),
		)
		if ok || limit != 0 || source != "none" {
			t.Fatalf("got (%d, %q, %v), want (0, %q, false)", limit, source, ok, "none")
		}
	})

	t.Run("cgroup clamping at 128 MiB floor", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath: "104857600\n", // 100 MiB -> 80 MiB -> clamped to 128 MiB
			}),
		)
		if !ok || limit != 128*mib || source != "cgroup-v2" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, 128*mib, "cgroup-v2")
		}
	})

	t.Run("cgroup clamping at 8 GiB ceiling", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			makeReadFile(map[string]string{
				cgroupV2MemoryMaxPath: "34359738368\n", // 32 GiB -> 25.6 GiB -> clamped to 8 GiB
			}),
		)
		if !ok || limit != 8*gib || source != "cgroup-v2" {
			t.Fatalf("got (%d, %q, %v), want (%d, %q, true)", limit, source, ok, 8*gib, "cgroup-v2")
		}
	})

	t.Run("missing or unreadable cgroup files return none without failing", func(t *testing.T) {
		limit, source, ok := resolveAgentMemoryLimit(
			makeGetenv(nil),
			func(string) ([]byte, error) { return nil, errors.New("permission denied") },
		)
		if ok || limit != 0 || source != "none" {
			t.Fatalf("got (%d, %q, %v), want (0, %q, false)", limit, source, ok, "none")
		}
	})
}

func TestAgentMemoryLimit_ApplyEnvPrecedence(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetMemoryLimit(prev)
	})

	t.Run("GOMEMLIMIT present does not alter runtime limit", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "1GiB")
		t.Setenv(agentMemoryLimitEnv, "256")

		before := debug.SetMemoryLimit(-1)
		limit, source, applied := ApplyAgentMemoryLimit()
		after := debug.SetMemoryLimit(-1)

		if applied || limit != 0 || source != "env:GOMEMLIMIT" {
			t.Fatalf("ApplyAgentMemoryLimit() = (%d, %q, %v), want (0, %q, false)", limit, source, applied, "env:GOMEMLIMIT")
		}
		if after != before {
			t.Fatalf("runtime memory limit changed from %d to %d when GOMEMLIMIT was set", before, after)
		}
	})

	t.Run("DOOPS_MEMORY_LIMIT_MIB sets runtime soft limit", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "")
		t.Setenv(agentMemoryLimitEnv, "512")

		limit, source, applied := ApplyAgentMemoryLimit()
		want := int64(512) * 1024 * 1024
		if !applied || limit != want || source != "env:DOOPS_MEMORY_LIMIT_MIB" {
			t.Fatalf("ApplyAgentMemoryLimit() = (%d, %q, %v), want (%d, %q, true)", limit, source, applied, want, "env:DOOPS_MEMORY_LIMIT_MIB")
		}
		if got := debug.SetMemoryLimit(-1); got != want {
			t.Fatalf("debug.SetMemoryLimit(-1) = %d, want %d", got, want)
		}
	})
}
