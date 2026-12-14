package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// rotationCanary marks payloads written by these tests. It must never appear in
// a rotation report.
const rotationCanary = "{{SECRET_jf6i4m2x}}"

var errRotationInjected = errors.New("injected rotation crash")

type rotationRow struct {
	credentialID   string
	versionID      string
	credentialType CredentialType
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
	vaults      []rotationRow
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

func rotationMachineLoginMAC(purpose, text string) (string, error) {
	rawKey := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if rawKey == "" {
		return "", ErrSecretKeyUnavailable
	}
	sum := sha256.Sum256([]byte(rawKey))
	derive := hmac.New(sha256.New, sum[:])
	derive.Write([]byte("doops/machine-login/v1/" + purpose))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func verifyMongoMachineLoginPasswordForTest(store *testMongoStore, assetID, username, password string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	creds := store.Collection("credentials")
	var acctDoc mongoMachineLoginAccountDoc
	err := creds.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_login_account"},
		{Key: "account.asset_id", Value: assetID},
		{Key: "account.username", Value: username},
	}).Decode(&acctDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var credDoc mongoCredentialAggregateDoc
	err = creds.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: acctDoc.Account.CredentialID},
		{Key: "credential.scope", Value: string(machineVaultScope)},
		{Key: "credential.type", Value: string(CredentialTypeOpaque)},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}).Decode(&credDoc)
	if err != nil {
		return false, err
	}
	var verDoc mongoCredentialAggregateDoc
	err = creds.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: acctDoc.Account.VersionID},
		{Key: "version.credential_id", Value: credDoc.Credential.ID},
		{Key: "version.state", Value: string(CredentialVersionActive)},
	}).Decode(&verDoc)
	if err != nil {
		return false, err
	}
	plain, err := store.decryptSecretWithAAD(
		verDoc.Version.PayloadCiphertext,
		machineLoginAAD(credDoc.Credential.ID, verDoc.Version.ID, verDoc.Version.PayloadDigest, assetID, username),
	)
	if err != nil {
		return false, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(plain), &payload); err != nil || payload.Data["username"] != username || payload.Data["password"] == "" {
		return false, ErrCredentialPayloadInvalid
	}
	return payload.Data["password"] == password, nil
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
			Name: name, Scope: CredentialScopePersonal, Type: CredentialTypeRegistry,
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
	legacyID, legacyVersionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
	legacyPayload := "{\"server\":\"legacy.example.com\",\"password\":\"" + rotationCanary + "-legacy\"}"
	ciphertext := encryptTestLegacyV1Secret(t, legacyPayload)
	now := time.Now().UTC()
	if _, err := store.Collection("credentials").InsertOne(ctx, buildMongoCredentialDoc(CredentialResource{
		ID:        legacyID,
		Name:      "rotation-legacy",
		Scope:     CredentialScopePersonal,
		OwnerID:   owner.ID,
		Type:      CredentialTypeRegistry,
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
		credentialID: legacyID, versionID: legacyVersionID, credentialType: CredentialTypeRegistry,
		payload: legacyPayload, legacy: true,
	}

	assets := []string{"asset-alpha", "asset-beta"}
	for i, asset := range assets {
		nowText := formatTime(now)
		if _, err := store.Collection("assets").InsertOne(ctx, bson.D{
			{Key: "_id", Value: "inventory_machine:" + asset},
			{Key: "kind", Value: "inventory_machine"},
			{Key: "status", Value: "active"},
			{Key: "updated_at", Value: nowText},
			{Key: "machine", Value: bson.D{
				{Key: "asset_id", Value: asset},
				{Key: "name", Value: asset},
				{Key: "kind", Value: "physical"},
				{Key: "address", Value: "10.0.0." + strconv.Itoa(i+1)},
				{Key: "created_at", Value: nowText},
				{Key: "revision", Value: int64(1)},
				{Key: "active", Value: true},
				{Key: "tags", Value: bson.A{}},
			}},
		}); err != nil {
			t.Fatalf("insert machine: %v", err)
		}
		row := rotationRow{
			assetID: asset, username: "deploy-" + strconv.Itoa(i),
			password: rotationCanary + "-vault-" + strconv.Itoa(i),
		}
		credID, versionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
		payloadBytes, err := json.Marshal(map[string]map[string]string{
			"data": {"username": row.username, "password": row.password},
		})
		if err != nil {
			t.Fatalf("marshal vault payload: %v", err)
		}
		digest, err := rotationMachineLoginMAC("payload/"+credID, string(payloadBytes))
		if err != nil {
			t.Fatalf("vault payload MAC: %v", err)
		}
		vaultCiphertext, err := store.encryptSecretWithAAD(string(payloadBytes), machineLoginAAD(credID, versionID, digest, row.assetID, row.username))
		if err != nil {
			t.Fatalf("encrypt vault payload: %v", err)
		}
		if _, err := store.Collection("credentials").InsertOne(ctx, buildMongoCredentialDoc(CredentialResource{
			ID:        credID,
			Name:      credID,
			Scope:     machineVaultScope,
			OwnerID:   owner.ID,
			Type:      CredentialTypeOpaque,
			State:     CredentialStateActive,
			CreatedBy: owner.ID,
			CreatedAt: now,
			UpdatedAt: now,
		})); err != nil {
			t.Fatalf("seed vault credential: %v", err)
		}
		if _, err := store.Collection("credentials").InsertOne(ctx, buildMongoCredentialVersionDoc(CredentialVersion{
			ID:            versionID,
			CredentialID:  credID,
			PayloadDigest: digest,
			State:         CredentialVersionActive,
			CreatedBy:     owner.ID,
			CreatedAt:     now,
			PromotedAt:    &now,
		}, vaultCiphertext, now)); err != nil {
			t.Fatalf("seed vault version: %v", err)
		}
		if _, err := store.Collection("credentials").InsertOne(ctx, bson.D{
			{Key: "_id", Value: "inventory_machine_login_account:" + row.assetID + ":" + row.username},
			{Key: "kind", Value: "inventory_machine_login_account"},
			{Key: "updated_at", Value: formatTime(now)},
			{Key: "account", Value: bson.D{
				{Key: "asset_id", Value: row.assetID},
				{Key: "username", Value: row.username},
				{Key: "credential_id", Value: credID},
				{Key: "version_id", Value: versionID},
			}},
		}); err != nil {
			t.Fatalf("seed vault login account: %v", err)
		}
		row.credentialID = credID
		row.versionID = versionID
		row.digest = digest
		row.credentialType = CredentialTypeOpaque
		seed.vaults = append(seed.vaults, row)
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
	for _, row := range seed.vaults {
		ok, err := verifyMongoMachineLoginPasswordForTest(store, row.assetID, row.username, row.password)
		if err != nil {
			t.Fatalf("match machine login %s/%s: %v", row.assetID, row.username, err)
		}
		if !ok {
			t.Fatalf("machine login %s/%s not readable", row.assetID, row.username)
		}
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
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 3, MachineLoginVault: 2})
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
	requireRotationReport(t, report, SecretRotationReport{AlreadyPrimary: 5})
	after := snapshotCiphertexts(t, store)
	if len(before) != 5 || len(after) != 5 {
		t.Fatalf("expected 5 stored payloads, got %d then %d", len(before), len(after))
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
	if report.CredentialVersions != 1 || report.MachineLoginVault != 0 {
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
	if pending := preview.CredentialVersions + preview.MachineLoginVault; pending != 4 {
		t.Fatalf("payloads still requiring the previous key = %d, want 4", pending)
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
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 3, MachineLoginVault: 2})
	if mac := storedSecretKeyMAC(t, store); mac != rotationKeyMAC(t, oldKey) {
		t.Fatalf("marker moved despite the injected failure")
	}
	preview, err := store.PreviewSecretRotation(context.Background())
	if err != nil || preview.CredentialVersions+preview.MachineLoginVault != 0 {
		t.Fatalf("payloads requiring the previous key = %+v, %v, want 0", preview, err)
	}

	report, err = store.RotateSecretKey(context.Background(), SecretRotationOptions{})
	if err != nil {
		t.Fatalf("recovery RotateSecretKey: %v", err)
	}
	requireRotationReport(t, report, SecretRotationReport{AlreadyPrimary: 5})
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
	vault := seed.vaults[0]
	var vaultDoc mongoCredentialAggregateDoc
	if err := store.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: vault.versionID},
	}).Decode(&vaultDoc); err != nil {
		t.Fatalf("read rotated vault ciphertext: %v", err)
	}
	ciphertext := vaultDoc.Version.PayloadCiphertext
	if _, err := store.decryptSecretWithAAD(ciphertext, nil); err == nil {
		t.Fatalf("vault payload opened without its AAD binding")
	}
	wrong := machineLoginAAD(vault.credentialID, vault.versionID, vault.digest, vault.assetID, "someone-else")
	if _, err := store.decryptSecretWithAAD(ciphertext, wrong); err == nil {
		t.Fatalf("vault payload opened with a wrong username binding")
	}
	if _, err := store.decryptSecretWithAAD(ciphertext, machineLoginAAD(vault.credentialID, vault.versionID, vault.digest, vault.assetID, vault.username)); err != nil {
		t.Fatalf("vault payload does not open with its real binding: %v", err)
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
	requireRotationReport(t, report, SecretRotationReport{CredentialVersions: 2, MachineLoginVault: 2, Skipped: 1})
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
