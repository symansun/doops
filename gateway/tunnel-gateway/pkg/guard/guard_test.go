package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoopbackPolicyBlocksExternalAndReservedPorts(t *testing.T) {
	p := NewLoopbackPolicy(8900, 19000)
	p.ReservePort(45678) // simulated dynamic localModelProxy port

	if err := p.Validate("127.0.0.1:8899"); err != nil {
		t.Fatalf("expected 127.0.0.1:8899 allowed, got %v", err)
	}
	if err := p.Validate("localhost:5173"); err != nil {
		t.Fatalf("expected localhost:5173 allowed, got %v", err)
	}
	if err := p.Validate("[::1]:3000"); err != nil {
		t.Fatalf("expected [::1]:3000 allowed, got %v", err)
	}
	for _, reserved := range []string{"127.0.0.1:8900", "127.0.0.1:19000", "127.0.0.1:45678"} {
		if err := p.Validate(reserved); !errors.Is(err, ErrPortReserved) {
			t.Fatalf("expected ErrPortReserved for %q, got %v", reserved, err)
		}
	}
	for _, external := range []string{"10.0.0.1:80", "192.168.1.10:443", "example.com:80", "169.254.169.254:80"} {
		if err := p.Validate(external); !errors.Is(err, ErrTargetForbidden) {
			t.Fatalf("expected ErrTargetForbidden for %q, got %v", external, err)
		}
	}
}

func TestLoopbackPolicyDynamicReservePortsFile(t *testing.T) {
	dir := t.TempDir()
	reserveFile := filepath.Join(dir, "reserved-ports.txt")
	p := NewLoopbackPolicy(8900, 19000)
	p.SetReservePortsFile(reserveFile)

	// Missing file is tolerated and does not block normal user preview ports.
	if err := p.Validate("127.0.0.1:41234"); err != nil {
		t.Fatalf("expected 41234 allowed before reserve file exists, got %v", err)
	}

	// Simulate openclaw / hermes / deeptutor writing their dynamically allocated control port.
	if err := os.WriteFile(reserveFile, []byte("41234\n41235, 41236\n"), 0o600); err != nil {
		t.Fatalf("write reserve file: %v", err)
	}
	for _, port := range []string{"127.0.0.1:41234", "localhost:41235", "[::1]:41236"} {
		if err := p.Validate(port); !errors.Is(err, ErrPortReserved) {
			t.Fatalf("expected ErrPortReserved for dynamic port %q, got %v", port, err)
		}
	}
	if !p.IsReserved(41235) {
		t.Fatalf("expected IsReserved(41235) = true")
	}
	reserved := p.ReservedPorts()
	for _, want := range []uint16{8900, 19000, 41234, 41235, 41236} {
		if _, ok := reserved[want]; !ok {
			t.Fatalf("ReservedPorts() missing %d: %+v", want, reserved)
		}
	}
	// Normal user preview port remains allowed.
	if err := p.Validate("127.0.0.1:5173"); err != nil {
		t.Fatalf("expected 5173 still allowed, got %v", err)
	}
}

func TestAllowlistPolicyExactAndCIDR(t *testing.T) {
	p, err := ParseAllowlistPolicy("192.168.150.228:443,10.20.0.0/16:8443")
	if err != nil {
		t.Fatalf("ParseAllowlistPolicy: %v", err)
	}
	if err := p.Validate("192.168.150.228:443"); err != nil {
		t.Fatalf("expected exact host allowed: %v", err)
	}
	if err := p.Validate("10.20.5.9:8443"); err != nil {
		t.Fatalf("expected CIDR host allowed: %v", err)
	}
	if err := p.Validate("192.168.150.228:22"); !errors.Is(err, ErrTargetForbidden) {
		t.Fatalf("expected wrong port forbidden, got %v", err)
	}
	if err := p.Validate("10.21.5.9:8443"); !errors.Is(err, ErrTargetForbidden) {
		t.Fatalf("expected outside CIDR forbidden, got %v", err)
	}
}
