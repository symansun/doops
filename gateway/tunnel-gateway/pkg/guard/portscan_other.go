//go:build !linux

package guard

import (
	"bufio"
	"strconv"
	"strings"

	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

// ScanListeningLoopbackPorts returns nil on non-Linux hosts unless the caller
// provides a custom PortScanner (e.g. desktop / test harnesses).
func ScanListeningLoopbackPorts(_ map[uint16]struct{}) []mux.DetectedPort {
	return nil
}

// ParseProcNetTCPForTest exposes the Linux /proc/net/tcp parser for cross-platform unit tests.
func ParseProcNetTCPForTest(raw string, ipv6 bool, reserved map[uint16]struct{}) []mux.DetectedPort {
	out := make(map[int]mux.DetectedPort)
	scanner := bufio.NewScanner(strings.NewReader(raw))
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 || fields[3] != "0A" {
			continue
		}
		localAddr, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		portNum, err := strconv.ParseUint(portHex, 16, 16)
		if err != nil || portNum == 0 || portNum > 65535 {
			continue
		}
		if _, blocked := reserved[uint16(portNum)]; blocked {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(localAddr))
		var allowed bool
		if !ipv6 {
			allowed = upper == "00000000" || strings.HasSuffix(upper, "7F")
		} else {
			allowed = upper == "00000000000000000000000000000000" ||
				upper == "00000000000000000000000001000000" ||
				(strings.HasPrefix(upper, "0000000000000000FFFF0000") && strings.HasSuffix(upper, "7F"))
		}
		if !allowed {
			continue
		}
		p := int(portNum)
		out[p] = mux.DetectedPort{
			Port:     p,
			Protocol: "http",
			Address:  "127.0.0.1:" + strconv.Itoa(p),
		}
	}
	res := make([]mux.DetectedPort, 0, len(out))
	for _, v := range out {
		res = append(res, v)
	}
	return res
}
