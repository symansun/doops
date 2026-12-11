package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWriteContentFromContentFlag(t *testing.T) {
	got, err := resolveWriteContent("hello", "", nil, os.Stdin)
	if err != nil {
		t.Fatalf("resolve content: %v", err)
	}
	if got != "hello" {
		t.Fatalf("content mismatch: %q", got)
	}
}

func TestResolveWriteContentFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pod.yaml")
	want := "apiVersion: v1\nkind: Pod\n"
	if err := os.WriteFile(path, []byte(want), 0644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	got, err := resolveWriteContent("", path, nil, os.Stdin)
	if err != nil {
		t.Fatalf("resolve file: %v", err)
	}
	if got != want {
		t.Fatalf("content mismatch: %q", got)
	}
}

func TestEncodeWriteContentPreservesBinaryAcrossJSON(t *testing.T) {
	raw := []byte{0x00, 0xff, 0x80, 0xfe, 0xc0, 0x80, 'A', '\n'}
	content, encoding := encodeWriteContent(raw)
	if encoding != "base64" {
		t.Fatalf("encoding = %q", encoding)
	}
	body, err := json.Marshal(map[string]interface{}{"content": content, "encoding": encoding})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, err := base64.StdEncoding.DecodeString(decoded.Content)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("bytes mismatch: %x", got)
	}
	if sha256.Sum256(got) != sha256.Sum256(raw) {
		t.Fatal("sha256 mismatch")
	}

	text := []byte("apiVersion: v1\nkind: Pod\n")
	content, encoding = encodeWriteContent(text)
	if encoding != "" || content != string(text) {
		t.Fatalf("text must stay a raw string, encoding=%q content=%q", encoding, content)
	}
	body, err = json.Marshal(map[string]string{"content": content})
	if err != nil {
		t.Fatalf("marshal text: %v", err)
	}
	decoded = struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal text: %v", err)
	}
	if decoded.Content != string(text) || sha256.Sum256([]byte(decoded.Content)) != sha256.Sum256(text) {
		t.Fatalf("text round-trip mismatch: %q", decoded.Content)
	}
}

func TestResolveWriteContentRejectsAmbiguousSources(t *testing.T) {
	if _, err := resolveWriteContent("hello", "fixture.txt", nil, os.Stdin); err == nil {
		t.Fatal("expected ambiguous source error")
	}
}
