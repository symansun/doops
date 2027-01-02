package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// rotationCanary marks payloads written by these tests. It must never appear in
// a rotation report.
const rotationCanary = "{{SECRET_jf6i4m2x}}"

var errRotationInjected = errors.New("injected rotation crash")

type rotationRow struct {
	credentialID   string
	versionID      string
	credentialType agentserver.CredentialType
	digest         string
	payload        string
	assetID        string
	username       string
	password       string
	legacy         bool
}

type rotationSeed struct {
	credentials []rotationRow
	legacy      rotationRow
}

func encryptTestLegacyV1Secret(t *testing.T, plaintext string) string {
	t.Helper()
	rawKey := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if rawKey == "" {
		t.Fatalf("encrypt legacy payload: %v", ErrSecretKeyUnavailable)
	}
	sum := sha256.Sum256([]byte(rawKey))
	gcm, err := secretGCMFor(sum[:])
	if err != nil {
		t.Fatalf("legacy cipher: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		t.Fatalf("legacy nonce: %v", err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return secretEnvelopePrefixV1 + base64.RawStdEncoding.EncodeToString(append(nonce, sealed...))
}

func decryptTestLegacyV1Secret(ciphertext string) (string, error) {
	rawPrimary := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if rawPrimary == "" {
		return "", ErrSecretKeyUnavailable
	}
	primary := sha256.Sum256([]byte(rawPrimary))
	if plain, err := openSecretEnvelopeWithKey(primary[:], ciphertext, nil); err == nil {
		return plain, nil
	}
	if rawPrev := strings.TrimSpace(os.Getenv(previousSecretKeyEnv)); rawPrev != "" {
		prev := sha256.Sum256([]byte(rawPrev))
		if plain, err := openSecretEnvelopeWithKey(prev[:], ciphertext, nil); err == nil {
			return plain, nil
		}
	}
	return "", ErrCredentialCiphertextInvalid
}

// seedRotationPayloads writes the three stored shapes the rotation must handle:
// ordinary credential versions bound by AAD, one legacy v1 envelope without an
// AAD, and two machine-login vault rows bound to different assets and usernames.
func seedRotationPayloads(t *testing.T, store *testMongoStore) rotationSeed {
	t.Helper()
	owner := createCredentialTestUser(t, store, "rotation-owner")
	var seed rotationSeed
	for i, name := range []string{"rotation-registry", "rotation-database"} {
		resource, err := store.CreateCredential(CredentialCreateRequest{
			Name: name, Scope: CredentialScopePersonal, Type: agentserver.CredentialTypeRegistry,
			OwnerID: owner.ID, CreatedBy: owner.ID,
		})
		if err != nil {
			t.Fatalf("create credential: %v", err)
		}
		payload := "{\"server\":\"" + name + ".example.com\",\"username\":\"owner\",\"password\":\"" + rotationCanary + "-" + strconv.Itoa(i) + "\"}"
		version, err := store.PutCredentialVersion(CredentialVersionPutRequest{
			CredentialID: resource.ID, CreatedBy: owner.ID, Activate: true,
			Payload: json.RawMessage(payload),
		})
		if err != nil {
			t.Fatalf("put credential version: %v", err)
		}
		seed.credentials = append(seed.credentials, rotationRow{
			credentialID: resource.ID, versionID: version.ID, credentialType: resource.Type,
			digest: version.PayloadDigest, payload: payload,
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// A v1 row is the pre-AAD shape: no binding, prefix v1.
	legacyID, legacyVersionID := "cred_"+agentserver.RandomHex(12), "credver_"+agentserver.RandomHex(12)
	legacyPayload := "{\"server\":\"legacy.example.com\",\"password\":\"" + rotationCanary + "-legacy\"}"
	ciphertext := encryptTestLegacyV1Secret(t, legacyPayload)
	now := time.Now().UTC()
	if _, err := store.Collection("credentials").InsertOne(ctx, buildMongoCredentialDoc(CredentialResource{
		ID:        legacyID,
		Name:      "rotation-legacy",
		Scope:     CredentialScopePersonal,
		OwnerID:   owner.ID,
		Type:      agentserver.CredentialTypeRegistry,
		State:     CredentialStateActive,
		CreatedBy: owner.ID,
		CreatedAt: now,
		UpdatedAt: now,
	})); err != nil {
		t.Fatalf("insert legacy credential: %v", err)
	}
	if _, err := store.Collection("credentials").InsertOne(ctx, buildMongoCredentialVersionDoc(CredentialVersion{
		ID:            legacyVersionID,
		CredentialID:  legacyID,
		PayloadDigest: credentialPayloadDigest([]byte(legacyPayload)),
		State:         CredentialVersionActive,
		CreatedBy:     owner.ID,
		CreatedAt:     now,
		PromotedAt:    &now,
	}, ciphertext, now)); err != nil {
		t.Fatalf("insert legacy version: %v", err)
	}
	seed.legacy = rotationRow{
		credentialID: legacyID, versionID: legacyVersionID, credentialType: agentserver.CredentialTypeRegistry,
		payload: legacyPayload, legacy: true,
	}
	return seed
}

// startRotationWindow writes the seed with the old key and then opens the
// two-key window, exactly as an operator would before running the rotation.
func startRotationWindow(t *testing.T, oldKey, newKey string) (*testMongoStore, rotationSeed) {
	t.Helper()
	t.Setenv(secretKeyEnv, oldKey)
	t.Setenv(previousSecretKeyEnv, "")
	store := openTestGatewayStoreDedicated(t, "", t.TempDir(), true)
	seed := seedRotationPayloads(t, store)
	markSecretKeyVerified(t, store)
	t.Setenv(secretKeyEnv, newKey)
	t.Setenv(previousSecretKeyEnv, oldKey)
	return store, seed
}

func rotationKeyMAC(t *testing.T, key string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return secretKeyMACValue(sum[:])
}

func storedSecretKeyMAC(t *testing.T, store *testMongoStore) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var doc struct {
		KeyMAC string `bson:"key_mac"`
	}
	if err := store.Collection(gatewayMongoSchemaCollection).FindOne(ctx, bson.D{
		{Key: "_id", Value: gatewayMongoSecretKeyMarkerID},
	}).Decode(&doc); err != nil {
		t.Fatalf("read key marker: %v", err)
	}
	return doc.KeyMAC
}

func requireSeedReadable(t *testing.T, store *testMongoStore, seed rotationSeed) {
	t.Helper()
	for _, row := range seed.credentials {
		got, err := store.ResolveCredentialPayload(row.credentialID, row.versionID)
		if err != nil {
			t.Fatalf("resolve credential %s: %v", row.credentialID, err)
		}
		if !bytes.Equal(got, []byte(row.payload)) {
			t.Fatalf("credential payload changed: got %q want %q", string(got), row.payload)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var legacyDoc mongoCredentialAggregateDoc
	if err := store.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: seed.legacy.versionID},
	}).Decode(&legacyDoc); err != nil {
		t.Fatalf("read legacy ciphertext: %v", err)
	}
	got, err := decryptTestLegacyV1Secret(legacyDoc.Version.PayloadCiphertext)
	if err != nil {
		t.Fatalf("decrypt legacy payload: %v", err)
	}
	if !bytes.Equal([]byte(got), []byte(seed.legacy.payload)) {
		t.Fatalf("legacy payload changed: got %q want %q", got, seed.legacy.payload)
	}
}

func snapshotCiphertexts(t *testing.T, store *testMongoStore) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cursor, err := store.Collection("credentials").Find(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
	})
	if err != nil {
		t.Fatalf("snapshot ciphertexts: %v", err)
	}
	defer cursor.Close(ctx)
	out := map[string]string{}
	for cursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			t.Fatalf("decode ciphertext: %v", err)
		}
		out[doc.Version.ID] = doc.Version.PayloadCiphertext
	}
	if err := cursor.Err(); err != nil {
		t.Fatalf("iterate ciphertexts: %v", err)
	}
	return out
}

func requireRotationReport(t *testing.T, got SecretRotationReport, want SecretRotationReport) {
	t.Helper()
	if got != want {
		t.Fatalf("rotation report = %+v, want %+v", got, want)
	}
}

func TestRotateSecretKeyWindowThenRestart(t *testing.T) {
	oldKey, newKey := syntheticMasterKey('o'), syntheticMasterKey('n')
	store, seed := startRotationWindow(t, oldKey, newKey)

	state, err := store.VerifySecretKey()
	if err != nil || state != GatewaySecretKeyRotationPending {
		t.Fatalf("VerifySecretKey in window = %v, %v, want rotation pending", state, err)
	}
	report, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{BatchSize: 2})
	if err != nil {
		t.Fatalf("RotateSecretKey: %v", err)
	}
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 3})
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, newKey) {
		t.Fatalf("key marker does not name the primary key")
	}
	requireSeedReadable(t, store, seed)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Only the new key: the rotation is complete and every payload reads.
	t.Setenv(previousSecretKeyEnv, "")
	reopened := reopenTestGatewayStore(t, store, true)
	markSecretKeyVerified(t, reopened)
	requireSeedReadable(t, reopened, seed)
	if err := reopened.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Only the old key: the marker no longer matches, so startup fails closed
	// instead of quietly falling back to the retired key.
	t.Setenv(secretKeyEnv, oldKey)
	retired := reopenTestGatewayStore(t, reopened, true)
	defer retired.Close()
	if state, err := retired.VerifySecretKey(); !errors.Is(err, ErrSecretKeyMismatch) {
		t.Fatalf("VerifySecretKey with retired key = %v, %v, want ErrSecretKeyMismatch", state, err)
	}
}

func TestRotateSecretKeyIsIdempotent(t *testing.T) {
	store, seed := startRotationWindow(t, syntheticMasterKey('o'), syntheticMasterKey('n'))
	defer store.Close()
	if _, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{}); err != nil {
		t.Fatalf("first RotateSecretKey: %v", err)
	}
	before := snapshotCiphertexts(t, store)
	report, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{})
	if err != nil {
		t.Fatalf("second RotateSecretKey: %v", err)
	}
	requireRotationReport(t, report, SecretRotationReport{AlreadyPrimary: 3})
	after := snapshotCiphertexts(t, store)
	if len(before) != 3 || len(after) != 3 {
		t.Fatalf("expected 3 stored payloads, got %d then %d", len(before), len(after))
	}
	for id, ciphertext := range before {
		if after[id] != ciphertext {
			t.Fatalf("rerun rewrote an already rotated payload")
		}
	}
	requireSeedReadable(t, store, seed)
}

func TestRotateSecretKeyResumesAfterBatchCrash(t *testing.T) {
	oldKey, newKey := syntheticMasterKey('o'), syntheticMasterKey('n')
	store, seed := startRotationWindow(t, oldKey, newKey)
	defer store.Close()

	report, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{
		BatchSize: 1,
		AfterBatchCommit: func(batch int) error {
			if batch == 1 {
				return errRotationInjected
			}
			return nil
		},
	})
	if !errors.Is(err, errRotationInjected) {
		t.Fatalf("interrupted rotation error = %v, want injected error", err)
	}
	if report.CredentialVersions != 1 {
		t.Fatalf("interrupted rotation report = %+v, want one committed credential batch", report)
	}
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, oldKey) {
		t.Fatalf("marker moved before every payload was rotated")
	}
	if state, err := store.VerifySecretKey(); err != nil || state != GatewaySecretKeyRotationPending {
		t.Fatalf("VerifySecretKey after crash = %v, %v, want rotation pending", state, err)
	}
	preview, err := store.PreviewSecretRotation(context.Background())
	if err != nil {
		t.Fatalf("preview pending payloads: %v", err)
	}
	if pending := preview.CredentialVersions; pending != 2 {
		t.Fatalf("payloads still requiring the previous key = %d, want 2", pending)
	}
	requireSeedReadable(t, store, seed)

	report, err = store.RotateSecretKey(context.Background(), SecretRotationOptions{BatchSize: 2})
	if err != nil {
		t.Fatalf("resumed RotateSecretKey: %v", err)
	}
	if report.Skipped != 0 {
		t.Fatalf("resumed rotation skipped %d payloads", report.Skipped)
	}
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, newKey) {
		t.Fatalf("resumed rotation did not move the marker to the primary key")
	}
	if state, err := store.VerifySecretKey(); err != nil || state != GatewaySecretKeyReady {
		t.Fatalf("VerifySecretKey after resume = %v, %v, want ready", state, err)
	}
}

func TestRotateSecretKeyRecoversWhenOnlyMarkerUpdateFailed(t *testing.T) {
	oldKey, newKey := syntheticMasterKey('o'), syntheticMasterKey('n')
	store, seed := startRotationWindow(t, oldKey, newKey)
	defer store.Close()

	report, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{
		BeforeMarkerCommit: func() error { return errRotationInjected },
	})
	if !errors.Is(err, errRotationInjected) {
		t.Fatalf("rotation error = %v, want injected error", err)
	}
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 3})
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, oldKey) {
		t.Fatalf("marker moved despite the injected failure")
	}
	preview, err := store.PreviewSecretRotation(context.Background())
	if err != nil || preview.CredentialVersions != 0 {
		t.Fatalf("payloads requiring the previous key = %+v, %v, want 0", preview, err)
	}

	report, err = store.RotateSecretKey(context.Background(), SecretRotationOptions{})
	if err != nil {
		t.Fatalf("recovery RotateSecretKey: %v", err)
	}
	requireRotationReport(t, report, SecretRotationReport{AlreadyPrimary: 3})
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, newKey) {
		t.Fatalf("recovery run did not move the marker to the primary key")
	}
	requireSeedReadable(t, store, seed)
}

func TestRotateSecretKeyPreservesPayloadBindings(t *testing.T) {
	store, seed := startRotationWindow(t, syntheticMasterKey('o'), syntheticMasterKey('n'))
	defer store.Close()
	if _, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{}); err != nil {
		t.Fatalf("RotateSecretKey: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	row := seed.credentials[0]
	var rowDoc mongoCredentialAggregateDoc
	if err := store.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: row.versionID},
	}).Decode(&rowDoc); err != nil {
		t.Fatalf("read rotated ciphertext: %v", err)
	}
	if _, err := store.decryptSecretWithAAD(rowDoc.Version.PayloadCiphertext, credentialPayloadAAD(row.credentialID, row.versionID, row.credentialType, "wrong-digest")); err == nil {
		t.Fatalf("credential payload opened with a wrong AAD")
	}
}

func TestRotateSecretKeyDoesNotOverwriteConcurrentWrite(t *testing.T) {
	store, seed := startRotationWindow(t, syntheticMasterKey('o'), syntheticMasterKey('n'))
	defer store.Close()
	row := seed.credentials[0]
	concurrent := "{\"server\":\"concurrent.example.com\",\"username\":\"other\",\"password\":\"" + rotationCanary + "-concurrent\"}"
	var injected bool
	report, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{
		BeforeBatchRewrite: func(batch int) error {
			if batch != 1 || injected {
				return nil
			}
			injected = true
			ciphertext, err := store.encryptSecretWithAAD(concurrent,
				credentialPayloadAAD(row.credentialID, row.versionID, row.credentialType, row.digest))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, err = store.Collection("credentials").UpdateOne(ctx, bson.D{
				{Key: "kind", Value: "credential_version"},
				{Key: "version.id", Value: row.versionID},
			}, bson.D{{Key: "$set", Value: bson.D{
				{Key: "version.payload_ciphertext", Value: ciphertext},
			}}})
			return err
		},
	})
	if err != nil {
		t.Fatalf("RotateSecretKey: %v", err)
	}
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 2, Skipped: 1})
	got, err := store.ResolveCredentialPayload(row.credentialID, row.versionID)
	if err != nil {
		t.Fatalf("resolve concurrently rewritten credential: %v", err)
	}
	if !bytes.Equal(got, []byte(concurrent)) {
		t.Fatalf("rotation overwrote a concurrent write: got %q", string(got))
	}
}

func TestSecretKeyRingRefusesEqualKeys(t *testing.T) {
	key := syntheticMasterKey('o')
	t.Setenv(secretKeyEnv, key)
	t.Setenv(previousSecretKeyEnv, key)
	store := openCredentialTestStore(t)
	if _, err := store.VerifySecretKey(); !errors.Is(err, ErrSecretKeyConflict) {
		t.Fatalf("VerifySecretKey with equal keys error = %v, want ErrSecretKeyConflict", err)
	}
	if _, err := store.RotateSecretKey(context.Background(), SecretRotationOptions{}); !errors.Is(err, ErrSecretKeyConflict) {
		t.Fatalf("RotateSecretKey with equal keys error = %v, want ErrSecretKeyConflict", err)
	}
	if !strings.Contains(ErrSecretKeyConflict.Error(), "gateway_secret_key_conflict") {
		t.Fatalf("conflict category missing from error text")
	}
}
