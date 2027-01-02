package agentserver

import (
	"log"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	agentMemoryLimitEnv          = "DOOPS_MEMORY_LIMIT_MIB"
	cgroupV2MemoryMaxPath        = "/sys/fs/cgroup/memory.max"
	cgroupV1MemoryLimitPath      = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
	minOverrideMemoryLimitMiB    = 64
	minCgroupMemoryLimitBytes    = int64(128) * 1024 * 1024
	maxCgroupMemoryLimitBytes    = int64(8) * 1024 * 1024 * 1024
	cgroupSentinelThresholdBytes = int64(1) << 50
	cgroupMemoryFraction         = 0.80
	bytesPerMiB                  = int64(1024 * 1024)
)

// ApplyAgentMemoryLimit configures Go's soft memory limit (GOMEMLIMIT) for the
// Agent process to avoid abrupt OOM kills inside memory-constrained containers.
//
// Precedence:
//  1. Explicit GOMEMLIMIT environment variable: left untouched (applied=false, source="env:GOMEMLIMIT").
//  2. Explicit DOOPS_MEMORY_LIMIT_MIB (>= 64 MiB): applied directly.
//  3. Container cgroup v2 (/sys/fs/cgroup/memory.max) or cgroup v1
//     (/sys/fs/cgroup/memory/memory.limit_in_bytes): 80% of the cgroup limit,
//     clamped to [128 MiB, 8 GiB].
//
// Missing or unreadable cgroup files never fail startup.
func ApplyAgentMemoryLimit() (limitBytes int64, source string, applied bool) {
	limitBytes, source, ok := resolveAgentMemoryLimit(os.Getenv, os.ReadFile)
	if !ok {
		return 0, source, false
	}
	debug.SetMemoryLimit(limitBytes)
	return limitBytes, source, true
}

func resolveAgentMemoryLimit(
	getenv func(string) string,
	readFile func(string) ([]byte, error),
) (limitBytes int64, source string, ok bool) {
	if getenv != nil && strings.TrimSpace(getenv("GOMEMLIMIT")) != "" {
		return 0, "env:GOMEMLIMIT", false
	}

	if getenv != nil {
		if rawOverride := strings.TrimSpace(getenv(agentMemoryLimitEnv)); rawOverride != "" {
			mib, err := strconv.ParseInt(rawOverride, 10, 64)
			if err != nil || mib < minOverrideMemoryLimitMiB || mib > math.MaxInt64/bytesPerMiB {
				log.Printf("⚠️ ignoring invalid %s=%q (must be integer MiB >= %d); falling back to cgroup detection",
					agentMemoryLimitEnv, rawOverride, minOverrideMemoryLimitMiB)
			} else {
				return mib * bytesPerMiB, "env:" + agentMemoryLimitEnv, true
			}
		}
	}

	if readFile == nil {
		return 0, "none", false
	}

	if cgroupBytes, found := readCgroupMemoryLimit(readFile, cgroupV2MemoryMaxPath); found {
		return clampCgroupMemoryLimit(cgroupBytes), "cgroup-v2", true
	}
	if cgroupBytes, found := readCgroupMemoryLimit(readFile, cgroupV1MemoryLimitPath); found {
		return clampCgroupMemoryLimit(cgroupBytes), "cgroup-v1", true
	}

	return 0, "none", false
}

func readCgroupMemoryLimit(readFile func(string) ([]byte, error), path string) (int64, bool) {
	raw, err := readFile(path)
	if err != nil {
		return 0, false
	}
	text := strings.TrimSpace(string(raw))
	if text == "" || strings.EqualFold(text, "max") {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n <= 0 || n >= cgroupSentinelThresholdBytes {
		return 0, false
	}
	return n, true
}

func clampCgroupMemoryLimit(cgroupBytes int64) int64 {
	limit := int64(float64(cgroupBytes) * cgroupMemoryFraction)
	if limit < minCgroupMemoryLimitBytes {
		return minCgroupMemoryLimitBytes
	}
	if limit > maxCgroupMemoryLimitBytes {
		return maxCgroupMemoryLimitBytes
	}
	return limit
}
