package gatewaycmd

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/user/doops/agent/internal/server"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	secretKeyTestEnvPrimary  = "DOOPS_GATEWAY_SECRET_KEY"
	secretKeyTestEnvPrevious = "DOOPS_GATEWAY_SECRET_KEY_PREVIOUS"
	secretKeyTestOldKey      = "int-63-old-master-key-3f9c"
	secretKeyTestNewKey      = "int-63-new-master-key-8a1d"
)

// secretKeyTestSeed describes a database written by the old key so the CLI can
// be exercised against the same rows a production rotation would find.
type secretKeyTestSeed struct {
	credentialID    string
	payloads        []string
	v2VersionIDs    []string
	v1VersionID     string
	v1Ciphertext    string
	vaultVersionIDs []string
	vaultCiphertext []string
}

func TestSecretKeyCLI(t *testing.T) {
	binary := buildGatewayCLI(t)

	t.Run("rotate rewrites every payload and keeps the keys out of output", func(t *testing.T) {
		t.Setenv(secretKeyTestEnvPrimary, secretKeyTestOldKey)
		t.Setenv(secretKeyTestEnvPrevious, "")
		env := newGatewayCmdMongoEnv(t)
		seed := seedSecretKeyTestStore(t, env)
		before := secretKeyTestCiphertexts(t, env)

		run := runSecretKeyTestCLI(t, binary, &env, map[string]string{
			secretKeyTestEnvPrimary:  secretKeyTestNewKey,
			secretKeyTestEnvPrevious: secretKeyTestOldKey,
		}, "secret-key", "rotate")
		if run.exitCode != 0 {
			t.Fatalf("rotate exit = %d, want 0\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
		}
		want := "secret-key rotate: credential_versions=3 machine_login_vault=2 skipped=0 already_primary=0\n"
		if !strings.Contains(run.stdout, want) {
			t.Fatalf("rotate stdout = %q, want line %q", run.stdout, want)
		}
		if !strings.Contains(run.stdout, "secret-key marker: rotated\n") {
			t.Fatalf("rotate stdout = %q, want the rotated marker", run.stdout)
		}
		t.Logf("rotate exit=%d stdout=%q", run.exitCode, run.stdout)
		assertSecretKeyTestNoLeak(t, run, seed, before)

		after := secretKeyTestCiphertexts(t, env)
		if len(after) != 5 {
			t.Fatalf("stored ciphertext rows = %d, want 5", len(after))
		}
		for id, value := range before {
			if after[id] == value {
				t.Fatalf("version %s ciphertext did not change during rotation", id)
			}
		}
		if gateway := secretKeyTestMarkerValue(t, env); gateway != secretKeyTestGatewayMAC(t, secretKeyTestNewKey) {
			t.Fatalf("marker after rotate: gateway=%q, want derived from the new key", gateway)
		}

		// Only the new key: the marker matches and every payload opens.
		t.Setenv(secretKeyTestEnvPrimary, secretKeyTestNewKey)
		t.Setenv(secretKeyTestEnvPrevious, "")
		fresh := env.openStore(t)
		if state, err := fresh.VerifySecretKey(); err != nil || state != server.GatewaySecretKeyReady {
			t.Fatalf("VerifySecretKey with the new key = (%v, %v), want Ready", state, err)
		}
		for i, versionID := range seed.v2VersionIDs {
			payload, err := fresh.ResolveCredentialPayload(seed.credentialID, versionID)
			if err != nil {
				t.Fatalf("resolve version %s with the new key: %v", versionID, err)
			}
			if string(payload) != seed.payloads[i] {
				t.Fatalf("version %s payload = %q, want %q", versionID, payload, seed.payloads[i])
			}
		}
		if err := fresh.CloseStore(); err != nil {
			t.Fatalf("close new-key store: %v", err)
		}

		// Only the new key, dry run: every credential and vault row is already
		// primary, including the historical v1 row that ResolveCredentialPayload
		// cannot read by design.
		run = runSecretKeyTestCLI(t, binary, &env, map[string]string{
			secretKeyTestEnvPrimary: secretKeyTestNewKey,
		}, "secret-key", "rotate", "-dry-run")
		if run.exitCode != 0 {
			t.Fatalf("new-key dry-run exit = %d, want 0\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
		}
		want = "secret-key rotate: dry_run=true credential_versions=0 machine_login_vault=0 skipped=0 already_primary=5\n"
		if !strings.Contains(run.stdout, want) {
			t.Fatalf("new-key dry-run stdout = %q, want line %q", run.stdout, want)
		}

		// Only the old key: the marker is the new key, so the store must refuse.
		t.Setenv(secretKeyTestEnvPrimary, secretKeyTestOldKey)
		t.Setenv(secretKeyTestEnvPrevious, "")
		oldStore := env.openStore(t)
		if _, err := oldStore.VerifySecretKey(); !errors.Is(err, server.ErrSecretKeyMismatch) {
			t.Fatalf("VerifySecretKey with only the old key = %v, want ErrSecretKeyMismatch", err)
		}
		if err := oldStore.CloseStore(); err != nil {
			t.Fatalf("close old-key store: %v", err)
		}

		// A second rotation rewrites nothing: all five rows stay byte-identical.
		stable := secretKeyTestCiphertexts(t, env)
		run = runSecretKeyTestCLI(t, binary, &env, map[string]string{
			secretKeyTestEnvPrimary:  secretKeyTestNewKey,
			secretKeyTestEnvPrevious: secretKeyTestOldKey,
		}, "secret-key", "rotate")
		if run.exitCode != 0 {
			t.Fatalf("second rotate exit = %d, want 0\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
		}
		want = "secret-key rotate: credential_versions=0 machine_login_vault=0 skipped=0 already_primary=5\n"
		if !strings.Contains(run.stdout, want) {
			t.Fatalf("second rotate stdout = %q, want line %q", run.stdout, want)
		}
		if again := secretKeyTestCiphertexts(t, env); !secretKeyTestSameStringMap(stable, again) {
			t.Fatalf("second rotate changed ciphertexts\nbefore: %v\nafter:  %v", stable, again)
		}
	})

	t.Run("dry-run counts pending rows and writes nothing", func(t *testing.T) {
		t.Setenv(secretKeyTestEnvPrimary, secretKeyTestOldKey)
		t.Setenv(secretKeyTestEnvPrevious, "")
		env := newGatewayCmdMongoEnv(t)
		seed := seedSecretKeyTestStore(t, env)
		beforeCiphertexts := secretKeyTestCiphertexts(t, env)
		beforeUpdatedAt := secretKeyTestVersionUpdatedAt(t, env)
		beforeVersions, beforeAccounts := secretKeyTestRowCounts(t, env)
		beforeGateway := secretKeyTestMarkerValue(t, env)

		run := runSecretKeyTestCLI(t, binary, &env, map[string]string{
			secretKeyTestEnvPrimary:  secretKeyTestNewKey,
			secretKeyTestEnvPrevious: secretKeyTestOldKey,
		}, "secret-key", "rotate", "-dry-run")
		if run.exitCode != 0 {
			t.Fatalf("dry-run exit = %d, want 0\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
		}
		want := "secret-key rotate: dry_run=true credential_versions=3 machine_login_vault=2 skipped=0 already_primary=0\n"
		if !strings.Contains(run.stdout, want) {
			t.Fatalf("dry-run stdout = %q, want line %q", run.stdout, want)
		}
		if !strings.Contains(run.stdout, "secret-key marker: unchanged (dry-run)\n") {
			t.Fatalf("dry-run stdout = %q, want the unchanged marker", run.stdout)
		}
		t.Logf("dry-run exit=%d stdout=%q", run.exitCode, run.stdout)
		assertSecretKeyTestNoLeak(t, run, seed, beforeCiphertexts)

		if afterVersions, afterAccounts := secretKeyTestRowCounts(t, env); afterVersions != beforeVersions || afterAccounts != beforeAccounts {
			t.Fatalf("dry-run changed row counts: versions %d→%d, accounts %d→%d", beforeVersions, afterVersions, beforeAccounts, afterAccounts)
		}
		if afterCiphertexts := secretKeyTestCiphertexts(t, env); !secretKeyTestSameStringMap(beforeCiphertexts, afterCiphertexts) {
			t.Fatalf("dry-run changed ciphertexts")
		}
		if afterUpdatedAt := secretKeyTestVersionUpdatedAt(t, env); !secretKeyTestSameStringMap(beforeUpdatedAt, afterUpdatedAt) {
			t.Fatalf("dry-run mutated credential version timestamps")
		}
		if gateway := secretKeyTestMarkerValue(t, env); gateway != beforeGateway {
			t.Fatalf("dry-run changed marker: gateway %q→%q", beforeGateway, gateway)
		}
	})

	t.Run("refuses key flags before opening the database", func(t *testing.T) {
		t.Setenv(secretKeyTestEnvPrimary, secretKeyTestOldKey)
		t.Setenv(secretKeyTestEnvPrevious, "")
		// Help must not win over the refusal: "any key flag exits 2" is absolute.
		if run := runSecretKeyTestCLI(t, binary, nil, nil, "secret-key", "-h", "-key", "value"); run.exitCode != 2 || !strings.Contains(run.stderr, "argv is visible") {
			t.Fatalf("help with a key flag: exit=%d stderr=%q", run.exitCode, run.stderr)
		}
		for _, flag := range []string{"-key", "--key", "-secret-key", "-previous-key", "-primary-key", "--secret-key=value"} {
			flag := flag
			t.Run(flag, func(t *testing.T) {
				env := newGatewayCmdMongoEnv(t)
				run := runSecretKeyTestCLI(t, binary, &env, map[string]string{
					secretKeyTestEnvPrimary:  secretKeyTestNewKey,
					secretKeyTestEnvPrevious: secretKeyTestOldKey,
				}, "secret-key", "rotate", flag, "value")
				if run.exitCode != 2 {
					t.Fatalf("exit = %d, want 2\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
				}
				t.Logf("%s exit=%d stderr_first_line=%q", flag, run.exitCode, strings.SplitN(run.stderr, "\n", 2)[0])
				if !strings.Contains(run.stderr, "argv is visible to every local user in 'ps' and is recorded in shell history") {
					t.Fatalf("stderr = %q, want the argv-visibility refusal", run.stderr)
				}
				env.assertDatabaseEmpty(t)
			})
		}
	})

	t.Run("failed rotation leaves the marker and rows unchanged", func(t *testing.T) {
		cases := []struct {
			name     string
			env      map[string]string
			category string
		}{
			{
				name:     "previous key missing",
				env:      map[string]string{secretKeyTestEnvPrimary: secretKeyTestNewKey},
				category: "gateway_secret_key_previous_missing",
			},
			{
				name:     "identical keys conflict",
				env:      map[string]string{secretKeyTestEnvPrimary: secretKeyTestNewKey, secretKeyTestEnvPrevious: secretKeyTestNewKey},
				category: "gateway_secret_key_conflict",
			},
			{
				name:     "wrong previous key",
				env:      map[string]string{secretKeyTestEnvPrimary: secretKeyTestNewKey, secretKeyTestEnvPrevious: "{{SECRET_7hq8m2aa}}"},
				category: "gateway_secret_key_rotation_payload",
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv(secretKeyTestEnvPrimary, secretKeyTestOldKey)
				t.Setenv(secretKeyTestEnvPrevious, "")
				env := newGatewayCmdMongoEnv(t)
				seed := seedSecretKeyTestStore(t, env)
				before := secretKeyTestCiphertexts(t, env)

				run := runSecretKeyTestCLI(t, binary, &env, tc.env, "secret-key", "rotate")
				if run.exitCode != 1 {
					t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", run.exitCode, run.stdout, run.stderr)
				}
				t.Logf("%s exit=%d stderr=%q", tc.name, run.exitCode, run.stderr)
				for _, want := range []string{
					"secret-key rotate: error=" + tc.category + "\n",
					"secret-key marker: unchanged reason=" + tc.category + "\n",
				} {
					if !strings.Contains(run.stderr, want) {
						t.Fatalf("stderr = %q, want line %q", run.stderr, want)
					}
				}
				assertSecretKeyTestNoLeak(t, run, seed, before)
				if after := secretKeyTestCiphertexts(t, env); !secretKeyTestSameStringMap(before, after) {
					t.Fatalf("failed rotation changed ciphertexts")
				}
				if gateway := secretKeyTestMarkerValue(t, env); gateway != "" {
					t.Fatalf("failed rotation changed marker: gateway=%q", gateway)
				}
			})
		}
	})

	t.Run("usage for help and unknown verbs", func(t *testing.T) {
		run := runSecretKeyTestCLI(t, binary, nil, nil, "secret-key", "-h")
		if run.exitCode != 0 || !strings.Contains(run.stdout, "usage: doops-gateway secret-key rotate [-dry-run]") || !strings.Contains(run.stdout, "DOOPS_GATEWAY_SECRET_KEY_PREVIOUS") {
			t.Fatalf("secret-key -h: exit=%d stdout=%q stderr=%q", run.exitCode, run.stdout, run.stderr)
		}
		run = runSecretKeyTestCLI(t, binary, nil, nil, "secret-key", "rotate", "-h")
		if run.exitCode != 0 || !strings.Contains(run.stdout, "usage: doops-gateway secret-key rotate [-dry-run]") {
			t.Fatalf("rotate -h: exit=%d stdout=%q stderr=%q", run.exitCode, run.stdout, run.stderr)
		}
		run = runSecretKeyTestCLI(t, binary, nil, nil, "secret-key")
		if run.exitCode != 2 || !strings.Contains(run.stderr, "usage: doops-gateway secret-key rotate [-dry-run]") {
			t.Fatalf("secret-key with no verb: exit=%d stderr=%q", run.exitCode, run.stderr)
		}
		run = runSecretKeyTestCLI(t, binary, nil, nil, "secret-key", "frobnicate")
		if run.exitCode != 2 || !strings.Contains(run.stderr, "unknown secret-key command: frobnicate") {
			t.Fatalf("unknown verb: exit=%d stderr=%q", run.exitCode, run.stderr)
		}
		run = runSecretKeyTestCLI(t, binary, nil, nil, "secret-key", "rotate", "extra-arg")
		if run.exitCode != 2 || !strings.Contains(run.stderr, "unexpected argument: extra-arg") {
			t.Fatalf("unexpected arg: exit=%d stderr=%q", run.exitCode, run.stderr)
		}
	})
}

func runSecretKeyTestCLI(t *testing.T, binary string, mongoEnv *gatewayCmdMongoEnv, env map[string]string, args ...string) cliRun {
	t.Helper()
	base := cliEnv()
	if mongoEnv != nil {
		base = mongoEnv.envSlice(base)
	}
	filtered := make([]string, 0, len(base)+len(env))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if name == secretKeyTestEnvPrimary || name == secretKeyTestEnvPrevious {
			continue
		}
		filtered = append(filtered, entry)
	}
	for name, value := range env {
		filtered = append(filtered, name+"="+value)
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = filtered
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return cliRun{stdout: stdout.String(), stderr: stderr.String(), exitCode: code}
}

func seedSecretKeyTestStore(t *testing.T, env gatewayCmdMongoEnv) secretKeyTestSeed {
	t.Helper()
	store := env.openStore(t)
	now := time.Now().UTC()
	resource, err := store.CreateCredentialAudited(server.CredentialCreateRequest{
		Name:      "secret-key-cli",
		Scope:     server.CredentialScopePersonal,
		Type:      server.CredentialTypeOpaque,
		OwnerID:   "owner-1",
		CreatedBy: "owner-1",
	}, 0)
	if err != nil {
		t.Fatalf("create credential: %v", err)
	}
	payloads := []string{
		`{"data":{"name":"first","value":"` + cliPasswordCanary + `"}}`,
		`{"data":{"name":"second","value":"` + cliPasswordCanary + `-second"}}`,
		`{"data":{"name":"third","value":"` + cliPasswordCanary + `-third"}}`,
	}
	var versionIDs []string
	for _, payload := range payloads {
		version, err := store.PutCredentialVersionAudited(server.CredentialVersionPutRequest{
			CredentialID: resource.ID,
			Payload:      json.RawMessage(payload),
			CreatedBy:    "owner-1",
		}, 0)
		if err != nil {
			t.Fatalf("put credential version: %v", err)
		}
		versionIDs = append(versionIDs, version.ID)
	}
	if err := store.CloseStore(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	credsColl := env.database(t).Collection("credentials")

	// Turn the third version into a pre-AAD v1 row: the rotation must keep the
	// v1 prefix while switching the key.
	seed := secretKeyTestSeed{
		credentialID: resource.ID,
		payloads:     payloads,
		v2VersionIDs: versionIDs[:2],
		v1VersionID:  versionIDs[2],
		v1Ciphertext: secretKeyTestV1Envelope(t, secretKeyTestOldKey, payloads[2]),
	}
	if _, err := credsColl.UpdateOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: seed.v1VersionID},
	}, bson.D{
		{Key: "$set", Value: bson.D{
			{Key: "version.payload_ciphertext", Value: seed.v1Ciphertext},
		}},
	}); err != nil {
		t.Fatalf("write v1 row: %v", err)
	}

	stamp := now.Format(time.RFC3339Nano)
	for i, username := range []string{"root", "ops"} {
		credentialID := fmt.Sprintf("cred_vault_%d", i+1)
		versionID := fmt.Sprintf("credver_vault_%d", i+1)
		assetID := fmt.Sprintf("asset_%d", i+1)
		digest := secretKeyTestDigest(fmt.Sprintf("vault-digest-%d", i+1))
		payload := `{"data":{"name":"` + username + `","value":"` + cliPasswordCanary + `-vault-` + username + `"}}`
		ciphertext := secretKeyTestV2Envelope(t, secretKeyTestOldKey, payload, secretKeyTestVaultAAD(credentialID, versionID, digest, assetID, username))
		if _, err := credsColl.InsertOne(ctx, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "status", Value: "active"},
			{Key: "updated_at", Value: stamp},
			{Key: "credential", Value: bson.D{
				{Key: "id", Value: credentialID},
				{Key: "name", Value: "vault-" + credentialID},
				{Key: "scope", Value: "machine_login"},
				{Key: "owner_id", Value: ""},
				{Key: "type", Value: "opaque"},
				{Key: "state", Value: "active"},
				{Key: "revoked_at", Value: ""},
				{Key: "created_by", Value: "owner-1"},
				{Key: "created_at", Value: stamp},
				{Key: "updated_at", Value: stamp},
			}},
		}); err != nil {
			t.Fatalf("insert vault credential: %v", err)
		}
		if _, err := credsColl.InsertOne(ctx, bson.D{
			{Key: "kind", Value: "credential_version"},
			{Key: "status", Value: "active"},
			{Key: "updated_at", Value: stamp},
			{Key: "version", Value: bson.D{
				{Key: "id", Value: versionID},
				{Key: "credential_id", Value: credentialID},
				{Key: "payload_ciphertext", Value: ciphertext},
				{Key: "payload_digest", Value: digest},
				{Key: "state", Value: "active"},
				{Key: "revoked_at", Value: ""},
				{Key: "created_by", Value: "owner-1"},
				{Key: "created_at", Value: stamp},
				{Key: "promoted_at", Value: ""},
			}},
		}); err != nil {
			t.Fatalf("insert vault version: %v", err)
		}
		if _, err := credsColl.InsertOne(ctx, bson.D{
			{Key: "_id", Value: "login_account:" + assetID + ":" + username},
			{Key: "kind", Value: "inventory_machine_login_account"},
			{Key: "updated_at", Value: stamp},
			{Key: "account", Value: bson.D{
				{Key: "asset_id", Value: assetID},
				{Key: "username", Value: username},
				{Key: "credential_id", Value: credentialID},
				{Key: "version_id", Value: versionID},
			}},
		}); err != nil {
			t.Fatalf("insert vault account: %v", err)
		}
		seed.vaultVersionIDs = append(seed.vaultVersionIDs, versionID)
		seed.vaultCiphertext = append(seed.vaultCiphertext, ciphertext)
	}
	return seed
}

func secretKeyTestCiphertexts(t *testing.T, env gatewayCmdMongoEnv) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cur, err := env.database(t).Collection("credentials").Find(ctx, bson.D{{Key: "kind", Value: "credential_version"}})
	if err != nil {
		t.Fatalf("query ciphertexts: %v", err)
	}
	defer cur.Close(ctx)
	out := map[string]string{}
	for cur.Next(ctx) {
		var doc struct {
			Version struct {
				ID                string `bson:"id"`
				PayloadCiphertext string `bson:"payload_ciphertext"`
			} `bson:"version"`
		}
		if err := cur.Decode(&doc); err != nil {
			t.Fatalf("decode ciphertext: %v", err)
		}
		out[doc.Version.ID] = doc.Version.PayloadCiphertext
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("iterate ciphertexts: %v", err)
	}
	return out
}

func secretKeyTestVersionUpdatedAt(t *testing.T, env gatewayCmdMongoEnv) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cur, err := env.database(t).Collection("credentials").Find(ctx, bson.D{{Key: "kind", Value: "credential_version"}})
	if err != nil {
		t.Fatalf("query version timestamps: %v", err)
	}
	defer cur.Close(ctx)
	out := map[string]string{}
	for cur.Next(ctx) {
		var doc struct {
			UpdatedAt string `bson:"updated_at"`
			Version   struct {
				ID string `bson:"id"`
			} `bson:"version"`
		}
		if err := cur.Decode(&doc); err != nil {
			t.Fatalf("decode version timestamp: %v", err)
		}
		out[doc.Version.ID] = doc.UpdatedAt
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("iterate version timestamps: %v", err)
	}
	return out
}

func secretKeyTestRowCounts(t *testing.T, env gatewayCmdMongoEnv) (versions, accounts int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	coll := env.database(t).Collection("credentials")
	var err error
	versions, err = coll.CountDocuments(ctx, bson.D{{Key: "kind", Value: "credential_version"}})
	if err != nil {
		t.Fatalf("count versions: %v", err)
	}
	accounts, err = coll.CountDocuments(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_account"}})
	if err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	return versions, accounts
}

func secretKeyTestMarkerValue(t *testing.T, env gatewayCmdMongoEnv) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var doc struct {
		KeyMAC string `bson:"key_mac"`
	}
	err := env.database(t).Collection("system_state").FindOne(ctx, bson.D{{Key: "_id", Value: "secret_key_marker"}}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ""
	}
	if err != nil {
		t.Fatalf("read secret_key_marker: %v", err)
	}
	return doc.KeyMAC
}

func secretKeyTestSameStringMap(a, b map[string]string) bool {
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

func assertSecretKeyTestNoLeak(t *testing.T, run cliRun, seed secretKeyTestSeed, ciphertexts map[string]string) {
	t.Helper()
	assertNoCredentialInOutput(t, run, secretKeyTestOldKey, secretKeyTestNewKey, cliPasswordCanary, seed.v1Ciphertext)
	for _, ciphertext := range ciphertexts {
		if strings.Contains(run.stdout, ciphertext) || strings.Contains(run.stderr, ciphertext) {
			t.Fatalf("ciphertext leaked into output: %q", ciphertext)
		}
	}
	for _, secret := range []string{"v1:", "v2:"} {
		if strings.Contains(run.stdout, secret) || strings.Contains(run.stderr, secret) {
			t.Fatalf("envelope prefix %q leaked into output: stdout=%q stderr=%q", secret, run.stdout, run.stderr)
		}
	}
}

func secretKeyTestKey(raw string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return sum[:]
}

func secretKeyTestGatewayMAC(t *testing.T, raw string) string {
	t.Helper()
	mac := hmac.New(sha256.New, secretKeyTestKey(raw))
	mac.Write([]byte("doops/gateway-secret-key-check/v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func secretKeyTestDigest(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func secretKeyTestVaultAAD(credentialID, versionID, digest, assetID, username string) []byte {
	return []byte(strings.Join([]string{"credential", credentialID, versionID, string(server.CredentialTypeOpaque), digest}, "\x00") + "\x00" + assetID + "\x00" + username)
}

func secretKeyTestV1Envelope(t *testing.T, rawKey, plaintext string) string {
	t.Helper()
	block, err := aes.NewCipher(secretKeyTestKey(rawKey))
	if err != nil {
		t.Fatalf("v1 cipher: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("v1 gcm: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatalf("v1 nonce: %v", err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	return "v1:" + base64.RawStdEncoding.EncodeToString(append(nonce, sealed...))
}

func secretKeyTestV2Envelope(t *testing.T, rawKey, plaintext string, aad []byte) string {
	t.Helper()
	block, err := aes.NewCipher(secretKeyTestKey(rawKey))
	if err != nil {
		t.Fatalf("v2 cipher: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("v2 gcm: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatalf("v2 nonce: %v", err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), aad)
	return "v2:" + base64.RawStdEncoding.EncodeToString(append(nonce, sealed...))
}
