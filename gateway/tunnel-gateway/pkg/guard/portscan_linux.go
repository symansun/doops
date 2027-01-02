//go:build linux

package guard

import (
	"bufio"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/user/doops/tunnel-gateway/pkg/mux"
)

// ScanListeningLoopbackPorts inspects /proc/net/tcp and /proc/net/tcp6 with zero
// external process dependencies (no lsof/ss required inside minimal worker containers),
// returning user-accessible listening TCP ports bound to loopback or wildcard interfaces.
func ScanListeningLoopbackPorts(reserved map[uint16]struct{}) []mux.DetectedPort {
	seen := make(map[int]mux.DetectedPort)
	parseProcNetTCP("/proc/net/tcp", false, reserved, seen)
	parseProcNetTCP("/proc/net/tcp6", true, reserved, seen)

	out := make([]mux.DetectedPort, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

func parseProcNetTCP(path string, ipv6 bool, reserved map[uint16]struct{}, out map[int]mux.DetectedPort) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	parseProcNetTCPReader(bufio.NewScanner(f), ipv6, reserved, out)
}

func parseProcNetTCPReader(scanner *bufio.Scanner, ipv6 bool, reserved map[uint16]struct{}, out map[int]mux.DetectedPort) {
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		// State "0A" == TCP_LISTEN
		if fields[3] != "0A" {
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
		if !isLoopbackOrWildcardHex(localAddr, ipv6) {
			continue
		}
		p := int(portNum)
		if _, exists := out[p]; !exists {
			out[p] = mux.DetectedPort{
				Port:     p,
				Protocol: "http",
				Address:  "127.0.0.1:" + strconv.Itoa(p),
			}
		}
	}
}

func isLoopbackOrWildcardHex(hexIP string, ipv6 bool) bool {
	upper := strings.ToUpper(strings.TrimSpace(hexIP))
	if !ipv6 {
		// Little-endian IPv4 in /proc/net/tcp: 0.0.0.0 => 00000000, 127.x.x.x => ends with "7F"
		return upper == "00000000" || strings.HasSuffix(upper, "7F")
	}
	// IPv6 wildcard :: => 32 zeros; ::1 => 00000000000000000000000001000000;
	// IPv4-mapped ::ffff:127.0.0.1 => 0000000000000000FFFF00000100007F
	return upper == "00000000000000000000000000000000" ||
		upper == "00000000000000000000000001000000" ||
		(strings.HasPrefix(upper, "0000000000000000FFFF0000") && strings.HasSuffix(upper, "7F"))
}
