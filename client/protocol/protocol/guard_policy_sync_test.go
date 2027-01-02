package protocol

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUTF8HeadTailPreservesEndsAndValidUTF8(t *testing.T) {
	short := "nsenter -t 1 -- kubectl get pods"
	if got := UTF8HeadTail(short, 128, 80, 30, " ... "); got != short {
		t.Fatalf("short string mutated: got %q", got)
	}

	longASCII := "nsenter -t 1 -m -u -i -n -p -- " + strings.Repeat("x", 400) + " --output=json"
	got := UTF8HeadTail(longASCII, 120, 60, 30, " ... [truncated] ... ")
	if len(got) > 120 {
		t.Fatalf("exceeded max bytes: len=%d got=%q", len(got), got)
	}
	if !strings.HasPrefix(got, "nsenter -t 1") {
		t.Fatalf("lost head prefix: %q", got)
	}
	if !strings.HasSuffix(got, "--output=json") {
		t.Fatalf("lost tail suffix: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8: %q", got)
	}

	// Multi-byte Chinese characters must never be split across rune boundaries.
	zh := strings.Repeat("运维审计命令记录", 20)
	gotZH := UTF8HeadTail(zh, 64, 25, 25, "...")
	if len(gotZH) > 64 {
		t.Fatalf("zh exceeded max bytes: len=%d", len(gotZH))
	}
	if !utf8.ValidString(gotZH) {
		t.Fatalf("zh split UTF-8 rune: %q", gotZH)
	}
	if !strings.HasPrefix(gotZH, "运维") || !strings.HasSuffix(gotZH, "记录") {
		t.Fatalf("zh lost head or tail: %q", gotZH)
	}
}

func TestClassifyHostAccess(t *testing.T) {
	cases := []struct {
		cmd      string
		wantOK   bool
		wantKind string
	}{
		{"nsenter -t 1 -m -u -i -n -p -- systemctl status kubelet", true, "nsenter"},
		{"/usr/bin/nsenter -t 1 -- id", true, "nsenter"},
		{"echo ok && nsenter -t 1 -- ls", true, "nsenter"},
		{"chroot /host /bin/bash -c id", true, "chroot_host"},
		{"cat /host/etc/kubernetes/admin.conf", true, "host_mount"},
		{"ls -la /host/var/log/messages", true, "host_mount"},
		{"kubectl get pods -A", false, ""},
		{"echo nsenter-docs", false, ""},
		{"cat /tmp/host/etc/hosts", false, ""},
	}
	for _, tc := range cases {
		ok, kind := ClassifyHostAccess(tc.cmd)
		if ok != tc.wantOK || kind != tc.wantKind {
			t.Errorf("ClassifyHostAccess(%q) = (%v, %q), want (%v, %q)", tc.cmd, ok, kind, tc.wantOK, tc.wantKind)
		}
	}
}
