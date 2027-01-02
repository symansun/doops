package agentserver

import (
	"crypto/rand"
	"crypto/rsa"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSSHHostKeyAcceptNewAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known_hosts")
	private, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := buildSSHHostKeyCallback(SshDialSpec{StrictHostKey: "accept-new", KnownHostsFile: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := cb("127.0.0.1:2222", nil, public); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("known_hosts mode = %o", info.Mode().Perm())
	}
	if err := cb("127.0.0.1:2222", nil, public); err != nil {
		t.Fatal(err)
	}
}

func TestSSHHostKeyStrictMissingPath(t *testing.T) {
	if _, err := buildSSHHostKeyCallback(SshDialSpec{StrictHostKey: "yes", KnownHostsFile: "/dev/null"}); err == nil {
		t.Fatal("expected strict callback error")
	}
}
