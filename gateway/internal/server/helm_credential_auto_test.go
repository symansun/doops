package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"strings"
	"testing"
)

// helmAutoCanary stands in for a repository password. No test or fixture may
// carry a real credential, and no assertion may expect this value back out.
const helmAutoCanary = "synthetic-helm-canary-not-a-real-password"

// helmAutoCredential creates an active helmRepository credential granted on
// cluster/instance for use=helmPull, which is what a target binds for Chart
// downloads.
func helmAutoCredential(
	t *testing.T, f *executionLifecycleFixture, owner CreatedToken, name string, scope agentserver.CredentialGrantScope,
) (CredentialResource, CredentialGrant) {
	t.Helper()
	var resource CredentialResource
	if err := json.Unmarshal(f.http(t, owner, http.MethodPost, "/v1/credentials",
		fmt.Sprintf(`{"name":%q,"scope":"personal","type":"helmRepository"}`, name), http.StatusOK), &resource); err != nil {
		t.Fatal(err)
	}
	version, err := f.store.PutCredentialVersion(CredentialVersionPutRequest{
		CredentialID: resource.ID, CreatedBy: resource.OwnerID, Activate: true,
		Payload: json.RawMessage(fmt.Sprintf(
			`{"url":"https://helm.example.com","username":"deploy","password":%q}`, helmAutoCanary)),
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(map[string]interface{}{"scope": scope})
	if err != nil {
		t.Fatal(err)
	}
	var grant CredentialGrant
	if err := json.Unmarshal(f.http(t, owner, http.MethodPost, "/v1/credentials/"+resource.ID+"/grants",
		string(encoded), http.StatusOK), &grant); err != nil {
		t.Fatal(err)
	}
	if resource.State != CredentialStateActive || version.State != CredentialVersionActive ||
		grant.State != CredentialStateActive {
		t.Fatal("fixture must have an active credential, version and grant")
	}
	return resource, grant
}

func helmAutoScope() agentserver.CredentialGrantScope {
	return agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseHelmPull}
}

// A change task uses the Helm credential already bound to the target, so the
// operator does not name again what the grant has already settled.
func TestApplyBindsTheTargetHelmCredentialWithoutNamingIt(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	resource, grant := helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", nil, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	if len(authorized) != 1 {
		t.Fatalf("authorized = %d, want 1", len(authorized))
	}
	item := authorized[0]
	if item.Authorized.Resource.ID != resource.ID || item.Authorized.Grant.ID != grant.ID {
		t.Fatalf("bound the wrong credential: %#v", item.Authorized)
	}
	if item.Reference.Scope.Use != agentserver.CredentialUseHelmPull {
		t.Fatalf("binding use = %q, want helmPull", item.Reference.Scope.Use)
	}
	// The automatic path must carry the same metadata the named path does.
	if item.Reference.Scope.Cluster != "dev" || item.Reference.Scope.Instance != "local" {
		t.Fatalf("binding lost its target: %#v", item.Reference.Scope)
	}
}

// Automatic selection is limited to a change task that pulls a Chart. Every
// other form must behave exactly as it did before.
func TestAutomaticHelmCredentialIsLimitedToTheDeploymentForm(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	for _, tc := range []struct {
		name   string
		action GatewayAction
		skill  string
		want   int
	}{
		{"apply", ActionExec, "", 1},
		{"read-only ask", ActionAsk, "", 0},
		{"doweb pulls no chart", ActionExec, "doweb", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
			helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
			auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
			if err != nil {
				t.Fatal(err)
			}
			authorized, err := f.hub.resolveExplicitCredentials(
				auth, "dev", "local", "do the thing", nil, tc.action, tc.skill)
			if err != nil {
				t.Fatalf("resolve credentials: %v", err)
			}
			if len(authorized) != tc.want {
				t.Fatalf("authorized = %d, want %d", len(authorized), tc.want)
			}
		})
	}
}

// A target with no Helm credential keeps downloading a public Chart
// anonymously; automatic selection must not turn that into a failure.
func TestApplyWithoutAnyHelmCredentialStaysAnonymous(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", nil, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	if len(authorized) != 0 {
		t.Fatalf("authorized = %d, want 0", len(authorized))
	}
}

// Naming a credential on a target that binds no Helm credential at all keeps
// working: discovery finds nothing to add, and the named selection stands on
// its own with the Chart still downloaded anonymously.
func TestNamingACredentialWithoutAnyHelmCredentialKeepsTheNamedOne(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	opaque, _, _ := credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{opaque.Name}, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	if len(authorized) != 1 || authorized[0].Authorized.Resource.ID != opaque.ID {
		t.Fatalf("named credential must stand alone, got %#v", authorized)
	}
}

// Only a helmPull credential is selected automatically. A registry, TLS or
// opaque credential writes a Secret into the namespace, so creating one still
// requires the operator to ask for it by name.
func TestAutomaticSelectionIgnoresCredentialsThatWriteSecrets(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", nil, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	if len(authorized) != 0 {
		t.Fatalf("authorized = %d, want 0 (only helmPull is automatic)", len(authorized))
	}
}

// Naming a credential that is not a Helm repository must not switch the
// automatic Helm selection off. A release can need both at once: the Chart
// comes from a private repository (helmPull, settled by the grant) while a
// runtime value needs a Secret in the namespace (opaque, which only the task
// can ask for by name). Dropping the repository credential because the task
// named the opaque one leaves the Chart download anonymous and fails the
// release, with no way to express the pair.
func TestNamingANonHelmCredentialKeepsTheAutomaticHelmSelection(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helm, _ := helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	opaque, _, _ := credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{opaque.Name}, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}

	selected := make(map[string]agentserver.CredentialType, len(authorized))
	for _, item := range authorized {
		selected[item.Authorized.Resource.ID] = item.Authorized.Resource.Type
	}
	if got := selected[opaque.ID]; got != agentserver.CredentialTypeOpaque {
		t.Fatalf("named opaque credential missing: type = %q, want %q", got, agentserver.CredentialTypeOpaque)
	}
	if got := selected[helm.ID]; got != agentserver.CredentialTypeHelmRepository {
		t.Fatalf("naming the opaque credential dropped the target's Helm credential: "+
			"type = %q, want %q (%d authorized)", got, agentserver.CredentialTypeHelmRepository, len(authorized))
	}
}

// Naming the Helm credential explicitly stays exactly one selection: discovery
// must not add the same credential a second time.
func TestNamingTheHelmCredentialDoesNotSelectItTwice(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helm, _ := helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	for _, names := range [][]string{{helm.Name}, {helm.ID}, {helm.Name, helm.ID}, {helm.ID, helm.Name}} {
		authorized, err := f.hub.resolveExplicitCredentials(
			auth, "dev", "local", "release app in apps", names, ActionExec, "")
		if err != nil {
			t.Fatalf("resolve credentials: %v", err)
		}
		if len(authorized) != 1 || authorized[0].Authorized.Resource.ID != helm.ID {
			t.Fatalf("named Helm credential must be selected once, count=%d", len(authorized))
		}
	}
}

// Adding the target's Helm credential beside a named one must not widen
// authority: a user without the target still gets nothing, so the pair cannot
// become a way to reach a credential the grant does not cover.
func TestNamingACredentialKeepsTargetAuthorityForTheAutomaticOne(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	opaque, _, _ := credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	outsider := f.user(t, "no-target", ScopeGrant{Cluster: "other", Instance: "other"})
	auth, err := f.store.VerifyUserToken(outsider.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	_, err = f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{opaque.Name}, ActionExec, "")
	if got := credentialErrorCategory(err); got != "credential_forbidden" {
		t.Fatalf("category = %q, want credential_forbidden (err=%v)", got, err)
	}
}

// The combined selection exposes the same metadata the named path does and
// nothing more: neither credential's payload may reach the bindings the model
// sees or the audit trail.
func TestNamingACredentialBesideTheAutomaticOneNeverReturnsPayloads(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	opaque, _, _ := credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{opaque.Name}, ActionExec, "")
	if err != nil || len(authorized) != 2 {
		t.Fatalf("resolve credentials: %v (%d authorized)", err, len(authorized))
	}
	events, err := f.store.ListAudit(100)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]interface{}{
		"authorized selection": authorized,
		"audit trail":          events,
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, canary := range []string{helmAutoCanary, credentialTargetPermissionCanary} {
			if strings.Contains(string(encoded), canary) {
				t.Fatalf("%s leaked a credential payload", name)
			}
		}
	}
}

func TestNamingANonHelmCredentialKeepsAllHelmCandidates(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helmAutoCredential(t, f, f.admin, "first-helm", helmAutoScope())
	helmAutoCredential(t, f, f.admin, "second-helm", helmAutoScope())
	opaque, _, _ := credentialTargetPermissionResource(t, f, f.admin,
		agentserver.CredentialGrantScope{Cluster: "dev", Instance: "local", Namespace: "apps", Use: agentserver.CredentialUseOpaqueSecret})
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{opaque.Name}, ActionExec, "")
	if err != nil || len(authorized) != 3 {
		t.Fatalf("expected named credential and both Helm candidates: count=%d err=%v", len(authorized), err)
	}
}

// Neither a public URL nor a workspace path requires choosing a private
// repository at the Gateway. The Agent matches the actual Chart origin.
func TestSeveralBoundHelmCredentialsWaitForTheActualChart(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	first, _ := helmAutoCredential(t, f, f.admin, "first-helm", helmAutoScope())
	second, _ := helmAutoCredential(t, f, f.admin, "second-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	for _, instruction := range []string{
		"release app in apps",
		"release app from https://public.example.test/app.tgz",
		"release app from session workspace charts/app",
	} {
		authorized, err := f.hub.resolveExplicitCredentials(
			auth, "dev", "local", instruction, nil, ActionExec, "")
		if err != nil || len(authorized) != 2 {
			t.Fatalf("expected both Helm candidates before Chart selection: count=%d err=%v", len(authorized), err)
		}
		selected := map[string]bool{}
		for _, item := range authorized {
			selected[item.Authorized.Resource.ID] = true
		}
		if !selected[first.ID] || !selected[second.ID] {
			t.Fatal("candidate selection lost a target-bound credential")
		}
		encoded, err := json.Marshal(authorized)
		if err != nil {
			t.Fatal(err)
		}
		assertCredentialCanaryNotInText(t, "candidate selection", string(encoded), helmAutoCanary)
	}
}

// Naming a credential keeps working and wins over discovery.
func TestNamedHelmCredentialStillTakesPrecedence(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	first, _ := helmAutoCredential(t, f, f.admin, "first-helm", helmAutoScope())
	helmAutoCredential(t, f, f.admin, "second-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}

	// Explicit selection narrows the candidates even when several are bound.
	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", []string{"first-helm"}, ActionExec, "")
	if err != nil {
		t.Fatalf("resolve credentials: %v", err)
	}
	if len(authorized) != 1 || authorized[0].Authorized.Resource.ID != first.ID {
		t.Fatalf("named selection ignored: %#v", authorized)
	}
}

// Automatic selection must not widen authority: a user without the target still
// gets nothing, and the credential's own grant still has to match the target.
func TestAutomaticHelmCredentialKeepsTargetAuthority(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	t.Run("user without the target", func(t *testing.T) {
		f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
		helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
		outsider := f.user(t, "no-target", ScopeGrant{Cluster: "other", Instance: "other"})
		auth, err := f.store.VerifyUserToken(outsider.Plaintext)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.hub.resolveExplicitCredentials(
			auth, "dev", "local", "release app in apps", nil, ActionExec, "")
		if got := credentialErrorCategory(err); got != "credential_forbidden" {
			t.Fatalf("category = %q, want credential_forbidden (err=%v)", got, err)
		}
	})
	t.Run("credential granted on another target", func(t *testing.T) {
		f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
		scope := helmAutoScope()
		scope.Cluster, scope.Instance = "other", "other"
		helmAutoCredential(t, f, f.admin, "elsewhere-helm", scope)
		auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
		if err != nil {
			t.Fatal(err)
		}
		authorized, err := f.hub.resolveExplicitCredentials(
			auth, "dev", "local", "release app in apps", nil, ActionExec, "")
		if err != nil {
			t.Fatalf("resolve credentials: %v", err)
		}
		if len(authorized) != 0 {
			t.Fatalf("authorized = %d, want 0 (grant is on another target)", len(authorized))
		}
	})
}

// A prompt carrying inline credential material is still rejected, whether or
// not a credential was named.
func TestAutomaticHelmCredentialStillRejectsInlineMaterial(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release with Authorization: Bearer abcdef123456", nil, ActionExec, "")
	if !errors.Is(err, agentserver.ErrInlineCredentialMaterial) {
		t.Fatalf("automatic selection must still reject inline material, got %v", err)
	}
}

// The automatic path must expose the same metadata the named path does and
// nothing more: the repository password stays inside the Gateway, so it may
// not reach the binding the model sees, nor the audit trail.
func TestAutomaticHelmCredentialNeverReturnsThePayload(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", strings.Repeat("m", 32))
	f := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	helmAutoCredential(t, f, f.admin, "target-helm", helmAutoScope())
	auth, err := f.store.VerifyUserToken(f.admin.Plaintext)
	if err != nil {
		t.Fatal(err)
	}
	authorized, err := f.hub.resolveExplicitCredentials(
		auth, "dev", "local", "release app in apps", nil, ActionExec, "")
	if err != nil || len(authorized) != 1 {
		t.Fatalf("resolve credentials: %v (%d authorized)", err, len(authorized))
	}
	events, err := f.store.ListAudit(100)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]interface{}{
		"authorized selection": authorized,
		"audit trail":          events,
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), helmAutoCanary) {
			t.Fatalf("%s leaked the credential payload", name)
		}
		if strings.Contains(string(encoded), "deploy") && strings.Contains(string(encoded), "password") {
			t.Fatalf("%s carries payload fields", name)
		}
	}
}

// helmCredentialIDs selects by stable ID so two resources sharing a name cannot
// make the automatic choice ambiguous, and reports each credential once.
func TestHelmCredentialIDsSelectsActiveHelmPullByID(t *testing.T) {
	helm := func(id string, state CredentialState, use agentserver.CredentialUse) CredentialListEntry {
		return CredentialListEntry{
			CredentialResource: CredentialResource{ID: id, Name: "shared", Type: agentserver.CredentialTypeHelmRepository, State: state},
			Grants:             []CredentialGrant{{Scope: agentserver.CredentialGrantScope{Use: use}}},
		}
	}
	for _, tc := range []struct {
		name    string
		entries []CredentialListEntry
		want    []string
	}{
		{"active helmPull", []CredentialListEntry{helm("cred_a", CredentialStateActive, agentserver.CredentialUseHelmPull)}, []string{"cred_a"}},
		{"same name, two IDs", []CredentialListEntry{
			helm("cred_a", CredentialStateActive, agentserver.CredentialUseHelmPull),
			helm("cred_b", CredentialStateActive, agentserver.CredentialUseHelmPull),
		}, []string{"cred_a", "cred_b"}},
		{"revoking is skipped", []CredentialListEntry{helm("cred_a", CredentialStateRevoking, agentserver.CredentialUseHelmPull)}, nil},
		{"other use is skipped", []CredentialListEntry{helm("cred_a", CredentialStateActive, agentserver.CredentialUseImagePull)}, nil},
		{"empty use falls back to the type", []CredentialListEntry{helm("cred_a", CredentialStateActive, "")}, []string{"cred_a"}},
		{"wrong type is skipped", []CredentialListEntry{{
			CredentialResource: CredentialResource{ID: "cred_a", Type: agentserver.CredentialTypeRegistry, State: CredentialStateActive},
			Grants:             []CredentialGrant{{Scope: agentserver.CredentialGrantScope{Use: agentserver.CredentialUseHelmPull}}},
		}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := helmCredentialIDs(tc.entries)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("helmCredentialIDs = %v, want %v", got, tc.want)
			}
		})
	}
}
