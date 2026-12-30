package server

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelmCredentialScopeOnlyBindsTargetAndUse(t *testing.T) {
	base := CredentialGrantScope{
		Cluster: "cluster-a", Instance: "instance-a", Namespace: "apps", Use: CredentialUseHelmPull,
		Workload: CredentialPlanWorkload{Kind: "deployment", Name: "frontend"}, HelmRelease: "zhiyong",
		HelmChart: "https://helm.example.com/charts/team/app/v/0.1.0-zyj.gold.tgz",
	}
	for name, mutate := range map[string]func(*CredentialGrantScope){
		"namespace": func(scope *CredentialGrantScope) { scope.Namespace = "other" },
		"workload": func(scope *CredentialGrantScope) {
			scope.Workload = CredentialPlanWorkload{Kind: "statefulset", Name: "other"}
		},
		"release": func(scope *CredentialGrantScope) { scope.HelmRelease = "other" },
		"chart": func(scope *CredentialGrantScope) {
			scope.HelmChart = "https://other.example/charts/other/v/1.0.0.tgz"
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			if !credentialScopeEqual(base, changed) {
				t.Fatal("unrelated Helm scope field blocked target-scoped credential use")
			}
		})
	}
}

func TestHelmCredentialScopeKeepsTargetExact(t *testing.T) {
	base := CredentialGrantScope{
		Cluster: "cluster-a", Instance: "instance-a", Namespace: "apps", Use: CredentialUseHelmPull,
		Workload: CredentialPlanWorkload{Kind: "deployment", Name: "frontend"}, HelmRelease: "zhiyong",
		HelmChart: "https://helm.example.com/charts/team/app/v/0.1.0-zyj.gold.tgz",
	}
	for name, mutate := range map[string]func(*CredentialGrantScope){
		"cluster":  func(scope *CredentialGrantScope) { scope.Cluster = "cluster-b" },
		"instance": func(scope *CredentialGrantScope) { scope.Instance = "instance-b" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			if credentialScopeEqual(base, changed) {
				t.Fatal("unrelated Helm scope change was accepted")
			}
		})
	}
}

func TestHelmCredentialGrantRotationReusesOneActiveGrant(t *testing.T) {
	t.Setenv("DOOPS_GATEWAY_SECRET_KEY", "credential-scope-test-master-key-32bytes")
	store := openCredentialTestStore(t)
	owner := createCredentialTestUser(t, store, "helm-owner")
	if err := store.SetUserAdmin(owner.ID, true); err != nil {
		t.Fatal(err)
	}
	resource, err := store.CreateCredential(CredentialCreateRequest{
		Name: "zhiyong-helm", Scope: CredentialScopePersonal, Type: CredentialTypeHelmRepository,
		OwnerID: owner.ID, CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := CredentialGrantScope{
		Cluster: "cluster-a", Instance: "instance-a", Namespace: "apps", Use: CredentialUseHelmPull,
		Workload: CredentialPlanWorkload{Kind: "deployment", Name: "frontend"}, HelmRelease: "zhiyong",
		HelmChart: "https://helm.example.com/charts/team/app/v/0.1.0-zyj.gold.tgz",
	}
	first, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: resource.ID, Scope: base, CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	rotated := base
	rotated.Namespace = "other"
	rotated.Workload = CredentialPlanWorkload{Kind: "statefulset", Name: "other"}
	rotated.HelmRelease = "other"
	rotated.HelmChart = "https://other.example/charts/other/v/1.0.0.tgz"
	second, err := store.CreateCredentialGrant(CredentialGrantCreateRequest{
		CredentialID: resource.ID, Scope: rotated, CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.Scope.HelmChart != rotated.HelmChart || second.Scope.Namespace != rotated.Namespace {
		t.Fatalf("Helm grant rotation created a new grant: first=%#v second=%#v", first, second)
	}
	grants, err := store.ActiveCredentialGrants(resource.ID)
	if err != nil || len(grants) != 1 {
		t.Fatalf("active grants after rotation = %#v, %v", grants, err)
	}
	matches, err := store.CredentialGrantsForContext(resource.ID, rotated)
	if err != nil || len(matches) != 1 || matches[0].ID != first.ID {
		t.Fatalf("rotated Helm grant was not reusable: %#v, %v", matches, err)
	}
}

func TestDatabaseCredentialScopeOnlyBindsTargetAndMaterializationNamespace(t *testing.T) {
	base := CredentialGrantScope{
		Cluster: "cluster-a", Instance: "instance-a", Namespace: "apps", Use: CredentialUseDatabase,
	}
	if err := validateCredentialGrantScope(base); err != nil {
		t.Fatalf("valid database scope rejected: %v", err)
	}
	for name, mutate := range map[string]func(*CredentialGrantScope){
		"missing cluster":  func(scope *CredentialGrantScope) { scope.Cluster = "" },
		"missing instance": func(scope *CredentialGrantScope) { scope.Instance = "" },
		"invalid use":      func(scope *CredentialGrantScope) { scope.Use = CredentialUse("invalid") },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			changed.RequiredKeys = append([]string(nil), base.RequiredKeys...)
			mutate(&changed)
			if err := validateCredentialGrantScope(changed); err == nil {
				t.Fatal("invalid database scope was accepted")
			}
		})
	}
}

func TestDatabaseCredentialScopeIgnoresCatalogExecutionContext(t *testing.T) {
	minimal := CredentialGrantScope{Cluster: "cluster-a", Instance: "instance-a", Namespace: "apps", Use: CredentialUseDatabase}
	withContext := minimal
	withContext.Workload = CredentialPlanWorkload{Kind: "deployment", Name: "orders"}
	withContext.DatabaseAssetID = "db_orders"
	withContext.EnvironmentID = "prod"
	withContext.DatabaseEngine = "postgres"
	withContext.DatabaseName = "orders"
	withContext.RequiredKeys = []string{"connection_uri"}
	if !credentialScopeEqual(minimal, withContext) {
		t.Fatal("database grant equality must ignore catalog execution context")
	}
}

func TestDatabaseCredentialTypeReusesOpaqueMaterializationOnly(t *testing.T) {
	if err := credentialTypeAllowsUse(CredentialTypeOpaque, CredentialUseDatabase); err != nil {
		t.Fatalf("opaque database credential rejected: %v", err)
	}
	if err := credentialTypeAllowsUse(CredentialTypeRegistry, CredentialUseDatabase); err == nil {
		t.Fatal("registry credential was accepted for database use")
	}
}

func TestCredentialResourceIDReferenceOnlyAcceptsStableResourceIDs(t *testing.T) {
	if !isCredentialResourceIDReference("cred_0123456789abcdef01234567") {
		t.Fatal("valid credential resource ID was not recognized")
	}
	for _, value := range []string{
		"agentcloud-edu-coder-postgres",
		"credgrant_0123456789abcdef01234567",
		"credver_0123456789abcdef01234567",
		"cred_0123456789abcdef0123456",
		"cred_0123456789abcdef012345678",
	} {
		if isCredentialResourceIDReference(value) {
			t.Fatalf("non-resource reference was accepted: %s", value)
		}
	}
}

func TestCredentialOperationErrorCategoryPreservesLifecycleReasons(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "missing active version", err: ErrCredentialVersionNotFound, want: "credential_version_not_found"},
		{name: "grant denied", err: ErrCredentialGrantDenied, want: "credential_grant_denied"},
		{name: "forbidden", err: ErrCredentialForbidden, want: "credential_forbidden"},
		{name: "revoked", err: ErrCredentialRevoked, want: "credential_revoked"},
		{name: "payload", err: ErrCredentialPayloadInvalid, want: "credential_payload_invalid"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if got := credentialOperationErrorCategory(testCase.err); got != testCase.want {
				t.Fatalf("credentialOperationErrorCategory(%v) = %q, want %q", testCase.err, got, testCase.want)
			}
		})
	}
	if got := credentialOperationErrorCategory(errors.New("opaque materialization failed")); got != "credential_operation_failed" {
		t.Fatalf("unexpected generic category: %q", got)
	}
}

func TestHelmMaterializationRequiresUsableNativeContext(t *testing.T) {
	resource := CredentialResource{ID: "cred_" + strings.Repeat("a", 24), Type: CredentialTypeHelmRepository}
	grantID := "credgrant_" + strings.Repeat("b", 24)
	reference := CredentialPlanReference{Scope: CredentialGrantScope{Namespace: "apps", Use: CredentialUseHelmPull}}
	valid := CredentialMaterialization{
		CredentialID: resource.ID, GrantID: grantID, VersionID: "credver_" + strings.Repeat("c", 24),
		ResourceName: credentialSecretName(resource.ID, grantID), Namespace: "apps", ResourceVersion: "native-7",
		Status: "verified", Digest: "sha256:" + strings.Repeat("d", 64), ContextKind: "helm-native",
		ContextSocket: filepath.Join(t.TempDir(), "doops-native-helm-test", "broker.sock"),
	}
	hub := &GatewayHub{}
	if err := hub.validateCredentialMaterializationResult(valid, resource, grantID, reference, nil, ""); err != nil {
		t.Fatalf("valid native context rejected: %v", err)
	}
	for name, mutate := range map[string]func(*CredentialMaterialization){
		"missing kind":   func(m *CredentialMaterialization) { m.ContextKind = "" },
		"missing socket": func(m *CredentialMaterialization) { m.ContextSocket = "" },
		"missing both":   func(m *CredentialMaterialization) { m.ContextKind, m.ContextSocket = "", "" },
		"invalid socket": func(m *CredentialMaterialization) { m.ContextSocket = "/tmp/unrelated.sock" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := valid
			mutate(&invalid)
			if err := hub.validateCredentialMaterializationResult(invalid, resource, grantID, reference, nil, ""); err == nil {
				t.Fatal("unusable native context would permit verification and promotion")
			}
		})
	}
	resource.Type = CredentialTypeOpaque
	invalid := valid
	invalid.ContextKind, invalid.SecretType, invalid.Digest = "", "Opaque", ""
	if err := hub.validateCredentialMaterializationResult(invalid, resource, grantID, reference, nil, ""); err == nil {
		t.Fatal("opaque Secret unexpectedly accepted a native context socket")
	}
}
