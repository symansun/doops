package agentserver

import (
	"net/netip"
	"strings"
)

// isForbiddenMetadataOrLinkLocalHost blocks cloud metadata endpoints and
// link-local/unspecified IP ranges to prevent SSRF via object-store endpoints
// or presigned pull URLs.
func IsForbiddenMetadataOrLinkLocalHost(rawHost string) bool {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
	if host == "" {
		return true
	}
	switch host {
	case "metadata", "metadata.google.internal", "metadata.goog", "metadata.azure.internal", "instance-data", "100.100.100.200":
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast()
}
