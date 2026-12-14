package server

import (
	"errors"
	"fmt"
)

const defaultSecretRotationBatchSize = 200

var (
	// ErrSecretRotationIncomplete means the self-check found stored payloads that
	// still need the previous key, so the marker was left alone. The rotation can
	// be rerun once the cause is fixed.
	ErrSecretRotationIncomplete = errors.New("secret key rotation incomplete: stored payloads still require the previous key")
	// ErrSecretRotationPayload means one stored payload could not be opened with
	// the primary or the previous key. It never carries ids, digests or
	// ciphertext.
	ErrSecretRotationPayload = errors.New("secret key rotation: stored payload cannot be decrypted with either configured key")
)

// SecretRotationOptions tunes one RotateSecretKey run. The zero value is safe.
type SecretRotationOptions struct {
	// BatchSize is the number of payload rows rewritten per transaction.
	BatchSize int
	// BeforeBatchRewrite is invoked after a batch is read and before its
	// transaction opens. A non-nil error aborts the run with that batch left
	// untouched. Tests use it to simulate a concurrent writer between the read
	// and the compare-and-set.
	BeforeBatchRewrite func(batch int) error
	// AfterBatchCommit is invoked after each committed batch. A non-nil error
	// aborts the run before the next batch and before the marker update; the
	// committed batches stay committed, which is exactly the crash shape the
	// rotation must survive.
	AfterBatchCommit func(batch int) error
	// BeforeMarkerCommit is invoked after the self-check passes and before the
	// marker transaction commits. A non-nil error leaves the marker untouched.
	BeforeMarkerCommit func() error
}

// SecretRotationReport is the audit-free summary of one rotation. It carries
// counts and table names only: no payload ids, digests, ciphertexts or
// plaintext.
type SecretRotationReport struct {
	CredentialVersions int
	MachineLoginVault  int
	Skipped            int
	AlreadyPrimary     int
}

// SecretRotationPreview is the dry-run result: how many stored payloads the next
// rotation would rewrite, split the same way the real report is. It carries
// counts only.
type SecretRotationPreview struct {
	CredentialVersions int
	MachineLoginVault  int
	AlreadyPrimary     int
}

// secretPayloadRow is one stored payload plus the bindings needed to rebuild its
// AAD exactly as the reader does.
type secretPayloadRow struct {
	table          string
	versionID      string
	credentialID   string
	credentialType CredentialType
	ciphertext     string
	digest         string
	assetID        string
	username       string
}

// RotateSecretKey rewrites every stored payload with the primary key, then moves
// the key marker to the primary key in its own transaction.
//
// It is restartable: a payload that already opens with the primary key is left
// untouched, and a crash between batches only leaves a mix that the previous key
// window still reads. The marker is written last, so an interrupted run keeps
// reporting GatewaySecretKeyRotationPending at startup instead of claiming a
// rotation that did not finish.
//
// Run it while the Gateway is stopped, or accept that a concurrent Gateway may
// write a payload with the previous key while it runs: the compare-and-set
// update makes a concurrent rewrite skip (and be retried by a later run) instead
// of being overwritten, and the self-check refuses to move the marker while any
// payload still needs the previous key. Rotation is a deliberate maintenance
// action, not a hot path.

// Self-check: nothing may still depend on the previous key. The marker is
// only moved after this holds, so a failed run still reads as pending.

// rewriteSecretPayloadBatch re-encrypts one batch inside a single transaction.
// Rows already opened by the primary key are counted, not rewritten.

// Compare-and-set: a row rewritten by someone else since the batch was
// read must not be overwritten. It is skipped and left for a later run,
// which the self-check enforces before the marker moves.
// Both shapes store their ciphertext in credential_versions: the vault
// binds that row, it does not own a second ciphertext column.

// secretPayloadAAD rebuilds the AAD and envelope prefix a stored row was written
// with. The prefix decides whether an AAD exists at all: v1 rows keep the
// unbound shape they were written with, v2 rows keep the binding they already
// have.
func secretPayloadAAD(row secretPayloadRow) (string, []byte) {
	prefix := secretEnvelopePrefixV2
	var aad []byte
	if row.table == secretRotationTableVault {
		aad = machineLoginAAD(row.credentialID, row.versionID, row.digest, row.assetID, row.username)
	} else {
		aad = credentialPayloadAAD(row.credentialID, row.versionID, row.credentialType, row.digest)
	}
	if hasSecretEnvelopePrefix(row.ciphertext, secretEnvelopePrefixV1) {
		return secretEnvelopePrefixV1, nil
	}
	return prefix, aad
}

func hasSecretEnvelopePrefix(ciphertext, prefix string) bool {
	return len(ciphertext) >= len(prefix) && ciphertext[:len(prefix)] == prefix
}

const (
	secretRotationTableCredentialVersions = "credential_versions"
	secretRotationTableVault              = "inventory_machine_login_accounts"
)

// readCredentialPayloadBatch reads ordinary (non machine-login) payload rows in
// id order after afterID.

// readVaultPayloadBatch reads machine-login vault payload rows in id order after
// afterID. The asset and username bindings come from the accounts row, because
// the AAD cannot be rebuilt without them.

// classifySecretPayload reports whether one stored row carries a payload and,
// if so, whether only the previous key opens it. Rotation, its self-check and
// its dry-run share this function so all three agree on what "needs the previous
// key" means.
func classifySecretPayload(ring secretKeyRing, row secretPayloadRow) (present, requiresPrevious bool, err error) {
	prefix, aad := secretPayloadAAD(row)
	raw, err := decodeSecretEnvelope(row.ciphertext, prefix)
	if err != nil {
		return false, false, err
	}
	if raw == nil {
		return false, false, nil
	}
	if _, err := openSecretEnvelopeRaw(ring.primary, raw, aad); err == nil {
		return true, false, nil
	}
	plain, err := openSecretEnvelopeRaw(ring.previous, raw, aad)
	if err != nil {
		return true, false, fmt.Errorf("%w: table %s", ErrSecretRotationPayload, row.table)
	}
	discardSecret(plain)
	return true, true, nil
}

// countSecretPayloadsRequiringPrevious counts stored payloads that only the
// previous key opens. When strict is true a payload that neither key opens is an
// error rather than ignored: the rotation must not certify a table it cannot
// read.

// commitSecretKeyMarker moves gateway_secret_key_check to the primary key in its
// own transaction, after every payload is known to be readable with it.

// The machine-login vault keeps its own key marker, derived from the same
// master key. Leaving it behind would make the vault unwritable the moment
// the previous key is dropped, so it moves in the same final transaction.
