package server

import (
	"context"
	"testing"
)

func requirePreview(t *testing.T, got SecretRotationPreview, want SecretRotationPreview) {
	t.Helper()
	if got != want {
		t.Fatalf("preview = %+v, want %+v", got, want)
	}
}

func TestPreviewSecretRotationCountsWithoutWriting(t *testing.T) {
	store, _ := startRotationWindow(t, syntheticMasterKey(0x61), syntheticMasterKey(0x62))
	defer store.Close()
	ctx := context.Background()

	beforeCiphertexts := snapshotCiphertexts(t, store)
	beforeGatewayMAC := storedSecretKeyMAC(t, store)

	requirePreview(t, mustPreviewSecretRotation(t, store), SecretRotationPreview{
		CredentialVersions: 3, MachineLoginVault: 2, AlreadyPrimary: 0,
	})
	if after := snapshotCiphertexts(t, store); !sameCiphertextSnapshot(beforeCiphertexts, after) {
		t.Fatalf("preview rewrote stored ciphertext")
	}
	if got := storedSecretKeyMAC(t, store); got != beforeGatewayMAC {
		t.Fatalf("preview changed the gateway marker")
	}

	// An independent store handle reads the same pending rows while the live
	// store is open without mutating stored ciphertexts or the key marker.
	concurrent := reopenTestGatewayStore(t, store, true)
	defer concurrent.Close()
	requirePreview(t, mustPreviewSecretRotation(t, concurrent), SecretRotationPreview{
		CredentialVersions: 3, MachineLoginVault: 2, AlreadyPrimary: 0,
	})
	if after := snapshotCiphertexts(t, store); !sameCiphertextSnapshot(beforeCiphertexts, after) {
		t.Fatalf("concurrent preview rewrote stored ciphertext")
	}
	if got := storedSecretKeyMAC(t, store); got != beforeGatewayMAC {
		t.Fatalf("concurrent preview changed the gateway marker")
	}

	if report, err := store.RotateSecretKey(ctx, SecretRotationOptions{}); err != nil {
		t.Fatalf("rotate: %v", err)
	} else {
		requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 3, MachineLoginVault: 2})
	}
	afterRotateCiphertexts := snapshotCiphertexts(t, store)
	afterRotateMAC := storedSecretKeyMAC(t, store)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	reopened := reopenTestGatewayStore(t, store, true)
	defer reopened.Close()
	requirePreview(t, mustPreviewSecretRotation(t, reopened), SecretRotationPreview{AlreadyPrimary: 5})
	if after := snapshotCiphertexts(t, reopened); !sameCiphertextSnapshot(afterRotateCiphertexts, after) {
		t.Fatalf("post-rotation preview rewrote stored ciphertext")
	}
	if got := storedSecretKeyMAC(t, reopened); got != afterRotateMAC {
		t.Fatalf("post-rotation preview changed the gateway marker")
	}
}

func mustPreviewSecretRotation(t *testing.T, store *testMongoStore) SecretRotationPreview {
	t.Helper()
	preview, err := store.PreviewSecretRotation(context.Background())
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return preview
}

func sameCiphertextSnapshot(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for id, value := range a {
		if b[id] != value {
			return false
		}
	}
	return true
}
