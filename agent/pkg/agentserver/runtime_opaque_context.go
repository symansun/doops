package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const RuntimeOpaqueContextKind = "runtime-opaque"

type runtimeOpaqueRecord struct {
	SessionID    string
	CredentialID string
	GrantID      string
	VersionID    string
	Namespace    string
	ResourceVer  string
	Digest       string
	Dir          string
	FilePath     string
}

var RuntimeOpaqueContexts = struct {
	sync.Mutex
	ByPath map[string]*runtimeOpaqueRecord `json:"-" yaml:"-"`
}{ByPath: make(map[string]*runtimeOpaqueRecord)}

func ValidRuntimeOpaqueEnvPath(path string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned != strings.TrimSpace(path) || !filepath.IsAbs(cleaned) {
		return false
	}
	base := filepath.Base(cleaned)
	parent := filepath.Base(filepath.Dir(cleaned))
	return base == "env.json" && strings.HasPrefix(parent, "doops-runtime-opaque-")
}

func MaterializeRuntimeOpaqueCredential(
	ctx context.Context,
	req CredentialMaterializeRequest,
	data map[string]string,
	digest string,
) (CredentialMaterialization, error) {
	if ctx.Err() != nil ||
		req.CredentialType != CredentialTypeOpaque ||
		(req.Scope.Use != CredentialUseOpaqueSecret && req.Scope.Use != CredentialUseDatabase) ||
		!ValidCredentialSHA256Digest(digest) ||
		len(data) == 0 {
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_invalid")
	}
	dir, err := os.MkdirTemp("", "doops-runtime-opaque-")
	if err != nil {
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_unavailable")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		_ = os.RemoveAll(dir)
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_unavailable")
	}
	filePath := filepath.Join(dir, "env.json")
	encoded, err := json.Marshal(data)
	if err != nil {
		_ = os.RemoveAll(dir)
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_invalid")
	}
	defer clear(encoded)

	file, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		_ = os.RemoveAll(dir)
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_unavailable")
	}
	_, writeErr := file.Write(encoded)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		shredRuntimeOpaqueDir(filePath, dir)
		return CredentialMaterialization{}, errors.New("runtime_opaque_context_unavailable")
	}

	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rec := &runtimeOpaqueRecord{
		SessionID:    req.SessionID,
		CredentialID: req.CredentialID,
		GrantID:      req.GrantID,
		VersionID:    req.VersionID,
		Namespace:    req.Scope.Namespace,
		ResourceVer:  "runtime-" + RandomHex(16),
		Digest:       digest,
		Dir:          dir,
		FilePath:     filePath,
	}
	RuntimeOpaqueContexts.Lock()
	RuntimeOpaqueContexts.ByPath[filePath] = rec
	RuntimeOpaqueContexts.Unlock()

	return CredentialMaterialization{
		CredentialID:    req.CredentialID,
		GrantID:         req.GrantID,
		VersionID:       req.VersionID,
		ResourceName:    CredentialSecretName(req.CredentialID, req.GrantID),
		Namespace:       req.Scope.Namespace,
		Status:          "verified",
		Digest:          digest,
		Keys:            keys,
		ResourceVersion: rec.ResourceVer,
		ContextKind:     RuntimeOpaqueContextKind,
		ContextSocket:   filePath,
	}, nil
}

func shredRuntimeOpaqueDir(filePath, dir string) {
	if info, err := os.Stat(filePath); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= 2<<20 {
		if f, openErr := os.OpenFile(filePath, os.O_WRONLY, 0600); openErr == nil {
			zeros := make([]byte, info.Size())
			_, _ = f.Write(zeros)
			_ = f.Sync()
			_ = f.Close()
		}
	}
	_ = os.RemoveAll(dir)
}

func CleanupRuntimeOpaqueCredential(req CredentialCleanupRequest) (bool, error) {
	var matched []*runtimeOpaqueRecord
	RuntimeOpaqueContexts.Lock()
	for path, rec := range RuntimeOpaqueContexts.ByPath {
		if rec.CredentialID != req.CredentialID || rec.GrantID != req.GrantID {
			continue
		}
		if req.SessionID != "" && rec.SessionID != req.SessionID {
			continue
		}
		if !req.AnyVersion && req.VersionID != "" && rec.VersionID != req.VersionID {
			continue
		}
		matched = append(matched, rec)
		delete(RuntimeOpaqueContexts.ByPath, path)
	}
	RuntimeOpaqueContexts.Unlock()
	if len(matched) == 0 {
		return req.RuntimeEnvOnly, nil
	}
	for _, rec := range matched {
		shredRuntimeOpaqueDir(rec.FilePath, rec.Dir)
	}
	return true, nil
}

func RuntimeOpaquePayloadDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}
