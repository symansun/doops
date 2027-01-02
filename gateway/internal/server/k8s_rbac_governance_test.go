package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestK8sRBACSpecValidationAndManifestRendering(t *testing.T) {
	id := k8sRBACIdentity{Namespace: "xct", ServiceAccount: "doops-agent"}

	// App ops preset defaults to writable workloads/pods/network/configmaps/jobs and NO secrets or pod_exec.
	spec, matrix, err := normalizeAndValidateK8sRBACSpec(k8sRBACSpec{
		Preset:           "app_ops",
		Namespaces:       []string{"xct-test", "xct", "xct"},
		AllowNodeMetrics: true,
	})
	if err != nil {
		t.Fatalf("normalize app_ops failed: %v", err)
	}
	if len(spec.Namespaces) != 2 || spec.Namespaces[0] != "xct" || spec.Namespaces[1] != "xct-test" {
		t.Fatalf("expected deduplicated sorted namespaces, got %+v", spec.Namespaces)
	}
	ruleMap := map[string]string{}
	for _, r := range matrix {
		ruleMap[r.ResourceGroup] = r.Access
	}
	if ruleMap["workloads"] != "write" || ruleMap["secrets"] != "none" || ruleMap["pod_exec"] != "none" {
		t.Fatalf("unexpected app_ops matrix: %+v", ruleMap)
	}

	manifest, objs, err := renderK8sRBACManifests(id, spec, matrix)
	if err != nil {
		t.Fatalf("render manifest failed: %v", err)
	}
	if !strings.Contains(manifest, "app.kubernetes.io/managed-by: doops-rbac-governance") {
		t.Fatalf("missing managed-by label in manifest:\n%s", manifest)
	}
	if strings.Contains(manifest, `"secrets"`) {
		t.Fatalf("app_ops default manifest must NOT grant secrets:\n%s", manifest)
	}
	if !strings.Contains(manifest, "kind: ClusterRoleBinding") || !strings.Contains(manifest, k8sRBACNodeStatsRole) {
		t.Fatalf("expected node stats ClusterRoleBinding when allow_node_metrics=true:\n%s", manifest)
	}
	if len(objs) != 6 { // 2 ns * (Role+RoleBinding) + ClusterRole + ClusterRoleBinding
		t.Fatalf("expected 6 managed objects, got %d: %+v", len(objs), objs)
	}

	// Reject shell injection / invalid DNS-1123 namespace names.
	for _, badNS := range []string{"ns;rm -rf /", "UPPER", "../escape", "bad_ns"} {
		if _, _, err := normalizeAndValidateK8sRBACSpec(k8sRBACSpec{
			Preset:     "readonly",
			Namespaces: []string{badNS},
		}); err == nil {
			t.Fatalf("expected invalid namespace %q to be rejected", badNS)
		}
	}
	// Reject empty namespaces and invalid custom group.
	if _, _, err := normalizeAndValidateK8sRBACSpec(k8sRBACSpec{Preset: "readonly"}); err == nil {
		t.Fatalf("expected empty namespaces to fail")
	}
	if _, _, err := normalizeAndValidateK8sRBACSpec(k8sRBACSpec{
		Preset:      "custom",
		Namespaces:  []string{"xct"},
		CustomRules: []k8sRBACCustomRule{{ResourceGroup: "bogus", Access: "read"}},
	}); err == nil {
		t.Fatalf("expected unknown resource group to fail")
	}
}

func TestK8sRBACNaturalLanguageAndRiskEvaluation(t *testing.T) {
	inspected := k8sRBACInspectResponse{
		Target:              k8sRBACTargetInfo{Cluster: "prod-east", Instance: "xct", Online: true, Mode: "kubernetes"},
		Identity:            k8sRBACIdentity{Namespace: "xct", ServiceAccount: "doops-agent"},
		ScopeSummary:        k8sRBACScopeSummary{Level: "cluster_admin", IsClusterAdmin: true, CanReadSecrets: true, CanWriteWorkloads: true},
		AvailableNamespaces: []string{"default", "xct", "xct-test", "app-node"},
		ClusterRoleBindings: []k8sRBACBindingRef{{Kind: "ClusterRoleBinding", Name: "xct-cluster-admin", RoleKind: "ClusterRole", RoleName: "cluster-admin"}},
		RoleBindings:        []k8sRBACBindingRef{{Kind: "RoleBinding", Namespace: "xct", Name: "xct-doops-agent-edit", RoleKind: "ClusterRole", RoleName: "edit"}},
		AuthorizedUsers:     []k8sRBACAuthorizedUser{{UserID: "u1", Username: "xct-op", IsAdmin: false, GrantScope: "prod-east/xct"}},
	}

	risks := evaluateK8sRBACRisks(inspected.ScopeSummary, inspected.AuthorizedUsers)
	if len(risks) == 0 || risks[0].Code != "cluster_admin_exposed_to_non_admin" || risks[0].Severity != "high" {
		t.Fatalf("expected high risk for cluster-admin exposed to non-admin, got %+v", risks)
	}

	// Pure audit query must stay read-only.
	intent, _, exp := deterministicK8sRBACPlan("查一下用户 xct-op 目前能访问哪些 K8s 资源？", inspected)
	if intent != "audit_only" || !strings.Contains(exp, "cluster-admin") {
		t.Fatalf("expected audit_only intent with cluster-admin summary, got intent=%s exp=%s", intent, exp)
	}

	// Shrink NL instruction parses preset, namespaces, allow_secrets=false, and legacy binding removal.
	intent2, spec2, _ := deterministicK8sRBACPlan("把 xct 权限收窄为只读排障，仅允许访问 xct 和 xct-test 命名空间，禁止查看 Secret", inspected)
	if intent2 != "mutate" {
		t.Fatalf("expected mutate intent, got %s", intent2)
	}
	if spec2.Preset != "readonly" {
		t.Fatalf("expected readonly preset, got %s", spec2.Preset)
	}
	if spec2.AllowSecrets == nil || *spec2.AllowSecrets {
		t.Fatalf("expected allow_secrets=false, got %v", spec2.AllowSecrets)
	}
	if len(spec2.Namespaces) != 2 {
		t.Fatalf("expected 2 matched namespaces [xct, xct-test], got %+v", spec2.Namespaces)
	}
	if len(spec2.RemoveBindings) != 2 {
		t.Fatalf("expected 2 legacy bindings scheduled for shrink removal, got %+v", spec2.RemoveBindings)
	}
}

func TestK8sRBACGovernanceEndToEndHTTP(t *testing.T) {
	f := monitorEngineFixture(t)
	nonAdmin := f.user(t, "xct-op", ScopeGrant{Cluster: "prod-east", Instance: "xct"})

	// Register two online K8s agents in cluster "prod-east": admin (controller) & xct (target).
	k8sTrue := true
	f.hub.registry.mu.Lock()
	f.hub.registry.sessions["prod-east/admin"] = &GatewayAgent{Cluster: "prod-east", Instance: "admin", Mode: "kubernetes", KubernetesAvailable: &k8sTrue}
	f.hub.registry.sessions["prod-east/xct"] = &GatewayAgent{Cluster: "prod-east", Instance: "xct", Mode: "kubernetes", KubernetesAvailable: &k8sTrue}
	f.hub.registry.mu.Unlock()

	var appliedYAMLCount int
	var deletedLegacyCount int
	legacyRemoved := false

	handler := newK8sRBACHandler(f.hub)
	handler.runShell = func(_ context.Context, cluster, instance, sessionID, command string) (string, error) {
		switch sessionID {
		case "k8s-rbac-inspect":
			if instance == "xct" {
				res := targetProbeResult{
					ServiceAccount:    "doops-agent",
					Namespace:         "xct",
					PodName:           "doops-agent-0",
					WhoAmI:            "system:serviceaccount:xct:doops-agent",
					IsClusterAdmin:    false,
					CanReadSecrets:    !legacyRemoved,
					CanExecPods:       !legacyRemoved,
					CanWriteWorkloads: true,
					CanManageRBAC:     false,
					Namespaces:        []string{"xct"},
				}
				raw, _ := json.Marshal(res)
				return k8sRBACJSONStartMark + string(raw) + k8sRBACJSONEndMark, nil
			}
			res := targetProbeResult{
				ServiceAccount: "doops-agent-admin",
				Namespace:      "doops",
				IsClusterAdmin: true,
				CanManageRBAC:  true,
				Namespaces:     []string{"default", "doops", "xct", "xct-test"},
			}
			raw, _ := json.Marshal(res)
			return k8sRBACJSONStartMark + string(raw) + k8sRBACJSONEndMark, nil

		case "k8s-rbac-ctrl":
			if instance != "admin" {
				raw, _ := json.Marshal(controllerProbeResult{CanManageRBAC: false})
				return k8sRBACJSONStartMark + string(raw) + k8sRBACJSONEndMark, nil
			}
			rbs := []k8sRBACBindingRef{}
			if !legacyRemoved {
				rbs = append(rbs, k8sRBACBindingRef{
					Kind: "RoleBinding", Namespace: "xct", Name: "xct-doops-agent-edit",
					RoleKind: "ClusterRole", RoleName: "edit", ManagedByDoops: false,
				})
			} else {
				rbs = append(rbs, k8sRBACBindingRef{
					Kind: "RoleBinding", Namespace: "xct", Name: "doops-rbac-xct-doops-agent",
					RoleKind: "Role", RoleName: "doops-rbac-xct-doops-agent", ManagedByDoops: true,
				})
			}
			res := controllerProbeResult{
				CanManageRBAC:       true,
				AvailableNamespaces: []string{"default", "doops", "xct", "xct-test"},
				ClusterRoleBindings: []k8sRBACBindingRef{},
				RoleBindings:        rbs,
			}
			raw, _ := json.Marshal(res)
			return k8sRBACJSONStartMark + string(raw) + k8sRBACJSONEndMark, nil

		case "k8s-rbac-apply":
			if strings.Contains(command, "--dry-run=server") {
				return "role.rbac.authorization.k8s.io/doops-rbac-xct-doops-agent configured (server dry run)\n", nil
			}
			appliedYAMLCount++
			return "role.rbac.authorization.k8s.io/doops-rbac-xct-doops-agent configured\n", nil

		case "k8s-rbac-prune":
			deletedLegacyCount++
			legacyRemoved = true
			return "rolebinding.rbac.authorization.k8s.io \"xct-doops-agent-edit\" deleted\n", nil

		case "k8s-rbac-verify":
			checks := []k8sRBACVerifyCheck{
				{Namespace: "xct", Resource: "pods", Verb: "list", Expected: true, Actual: true, Passed: true},
				{Namespace: "xct", Resource: "deployments.apps", Verb: "patch", Expected: true, Actual: true, Passed: true},
				{Namespace: "xct", Resource: "secrets", Verb: "get", Expected: false, Actual: false, Passed: true},
				{Namespace: "xct", Resource: "pods/exec", Verb: "create", Expected: false, Actual: false, Passed: true},
			}
			raw, _ := json.Marshal(checks)
			return k8sRBACJSONStartMark + string(raw) + k8sRBACJSONEndMark, nil
		}
		return "", nil
	}

	doReq := func(tok CreatedToken, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok.Plaintext != "" {
			req.Header.Set("Authorization", "Bearer "+tok.Plaintext)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.Handle(rec, req)
		return rec
	}

	// 1. Non-admin is strictly denied (403) across inspect, plan, and apply.
	if rec := doReq(nonAdmin, http.MethodGet, "/v1/admin/k8s-rbac/inspect?cluster=prod-east&instance=xct", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin inspect want 403, got %d", rec.Code)
	}
	if rec := doReq(nonAdmin, http.MethodPost, "/v1/admin/k8s-rbac/plan", `{"mode":"natural_language","cluster":"prod-east","instance":"xct","message":"收窄为只读"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin plan want 403, got %d", rec.Code)
	}
	if rec := doReq(nonAdmin, http.MethodPost, "/v1/admin/k8s-rbac/apply", `{"confirm":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin apply want 403, got %d", rec.Code)
	}

	// 2. Admin inspect discovers SA identity, auto-picks controller prod-east/admin, lists xct-op user & Secret risk.
	rec := doReq(f.admin, http.MethodGet, "/v1/admin/k8s-rbac/inspect?cluster=prod-east&instance=xct", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin inspect want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var insp k8sRBACInspectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &insp); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	if insp.Identity.Namespace != "xct" || insp.Identity.ServiceAccount != "doops-agent" {
		t.Fatalf("unexpected identity: %+v", insp.Identity)
	}
	if insp.Controller == nil || insp.Controller.Instance != "admin" || !insp.Controller.CanManageRBAC {
		t.Fatalf("expected auto-selected controller prod-east/admin, got %+v", insp.Controller)
	}
	if len(insp.AuthorizedUsers) == 0 || insp.AuthorizedUsers[0].Username != "xct-op" {
		t.Fatalf("expected xct-op in authorized_users, got %+v", insp.AuthorizedUsers)
	}

	// 3. Anti-self-lockout blocks admin controller from stripping its own bindings.
	selfPlanRec := doReq(f.admin, http.MethodPost, "/v1/admin/k8s-rbac/plan", `{
		"mode": "structured",
		"cluster": "prod-east", "instance": "admin",
		"controller_cluster": "prod-east", "controller_instance": "admin",
		"spec": {"preset": "readonly", "namespaces": ["doops"], "prune_managed_bindings": true}
	}`)
	if selfPlanRec.Code != http.StatusBadRequest || !strings.Contains(selfPlanRec.Body.String(), "rbac_self_mutation_blocked") {
		t.Fatalf("expected 400 rbac_self_mutation_blocked, got %d: %s", selfPlanRec.Code, selfPlanRec.Body.String())
	}

	// 4. Natural-language plan for prod-east/xct produces valid dry-run plan + digest.
	nlPlanRec := doReq(f.admin, http.MethodPost, "/v1/admin/k8s-rbac/plan", `{
		"mode": "natural_language",
		"cluster": "prod-east", "instance": "xct",
		"message": "把 xct 收窄为应用运维权限，仅覆盖 xct 和 xct-test 命名空间，禁止查看 Secret"
	}`)
	if nlPlanRec.Code != http.StatusOK {
		t.Fatalf("NL plan want 200, got %d: %s", nlPlanRec.Code, nlPlanRec.Body.String())
	}
	var plan k8sRBACPlanResponse
	if err := json.Unmarshal(nlPlanRec.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if !plan.DryRunOK || plan.PlanDigest == "" || plan.Spec == nil {
		t.Fatalf("expected dry_run_ok plan with digest, got %+v", plan)
	}
	if len(plan.Diff.BindingsToRemove) != 1 || plan.Diff.BindingsToRemove[0].Name != "xct-doops-agent-edit" {
		t.Fatalf("expected legacy RoleBinding queued for shrink deletion, got %+v", plan.Diff.BindingsToRemove)
	}

	// 5. Apply fails closed on missing confirm or mismatched plan_digest.
	badConfirmBody, _ := json.Marshal(k8sRBACApplyRequest{
		Cluster: "prod-east", Instance: "xct",
		ControllerCluster: "prod-east", ControllerInstance: "admin",
		Spec: *plan.Spec, PlanDigest: plan.PlanDigest, Confirm: false,
	})
	if r := doReq(f.admin, http.MethodPost, "/v1/admin/k8s-rbac/apply", string(badConfirmBody)); r.Code != http.StatusBadRequest {
		t.Fatalf("apply without confirm want 400, got %d", r.Code)
	}
	badDigestBody, _ := json.Marshal(k8sRBACApplyRequest{
		Cluster: "prod-east", Instance: "xct",
		ControllerCluster: "prod-east", ControllerInstance: "admin",
		Spec: *plan.Spec, PlanDigest: "0000000000000000", Confirm: true,
	})
	if r := doReq(f.admin, http.MethodPost, "/v1/admin/k8s-rbac/apply", string(badDigestBody)); r.Code != http.StatusConflict {
		t.Fatalf("apply with stale digest want 409, got %d", r.Code)
	}

	// 6. Valid apply executes YAML + prunes legacy binding + verifies with kubectl auth can-i.
	goodApplyBody, _ := json.Marshal(k8sRBACApplyRequest{
		Cluster: "prod-east", Instance: "xct",
		ControllerCluster: "prod-east", ControllerInstance: "admin",
		Spec: *plan.Spec, PlanDigest: plan.PlanDigest, Confirm: true,
	})
	applyRec := doReq(f.admin, http.MethodPost, "/v1/admin/k8s-rbac/apply", string(goodApplyBody))
	if applyRec.Code != http.StatusOK {
		t.Fatalf("apply want 200, got %d: %s", applyRec.Code, applyRec.Body.String())
	}
	var applied k8sRBACApplyResponse
	if err := json.Unmarshal(applyRec.Body.Bytes(), &applied); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if !applied.Applied || !applied.Verified || appliedYAMLCount != 1 || deletedLegacyCount != 1 {
		t.Fatalf("expected verified apply + 1 prune, got applied=%+v yaml=%d del=%d", applied, appliedYAMLCount, deletedLegacyCount)
	}
	if applied.RefreshedInspect == nil || applied.RefreshedInspect.ScopeSummary.CanReadSecrets {
		t.Fatalf("expected refreshed inspect showing can_read_secrets=false, got %+v", applied.RefreshedInspect)
	}
}

func TestK8sRBACControllerBusyRetryAndNoFalseSelfLockout(t *testing.T) {
	f := monitorEngineFixture(t)
	k8sTrue := true
	f.hub.registry.mu.Lock()
	f.hub.registry.sessions["prod-east/admin"] = &GatewayAgent{Cluster: "prod-east", Instance: "admin", Mode: "kubernetes", KubernetesAvailable: &k8sTrue}
	f.hub.registry.sessions["prod-east/xct"] = &GatewayAgent{Cluster: "prod-east", Instance: "xct", Mode: "kubernetes", KubernetesAvailable: &k8sTrue}
	f.hub.registry.mu.Unlock()

	targetProbeJSON, _ := json.Marshal(targetProbeResult{
		ServiceAccount:    "doops-agent",
		Namespace:         "xct",
		IsClusterAdmin:    false,
		CanReadSecrets:    true,
		CanWriteWorkloads: true,
		Namespaces:        []string{"xct"},
	})
	ctrlProbeJSON, _ := json.Marshal(controllerProbeResult{
		CanManageRBAC:       true,
		AvailableNamespaces: []string{"default", "xct"},
		RoleBindings: []k8sRBACBindingRef{
			{Kind: "RoleBinding", Namespace: "xct", Name: "xct-doops-agent-edit", RoleKind: "ClusterRole", RoleName: "edit"},
		},
	})

	// Case 1: Transient "target busy" on both controller probe and dry-run recovers cleanly via retry.
	ctrlCalls := 0
	dryRunCalls := 0
	handler := newK8sRBACHandler(f.hub)
	handler.busyBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	handler.runShell = func(_ context.Context, _, instance, sessionID, _ string) (string, error) {
		switch sessionID {
		case "k8s-rbac-inspect":
			return k8sRBACJSONStartMark + string(targetProbeJSON) + k8sRBACJSONEndMark, nil
		case "k8s-rbac-ctrl":
			ctrlCalls++
			if ctrlCalls <= 2 {
				return "", errors.New("target busy: active operation op_short_1")
			}
			return k8sRBACJSONStartMark + string(ctrlProbeJSON) + k8sRBACJSONEndMark, nil
		case "k8s-rbac-apply":
			dryRunCalls++
			if dryRunCalls == 1 {
				return "", errors.New("target busy: active operation op_short_2")
			}
			return "role.rbac.authorization.k8s.io/doops-rbac-xct-doops-agent configured (server dry run)\n", nil
		}
		return "", nil
	}

	doPlan := func(h *k8sRBACHandler, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/k8s-rbac/plan", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.admin.Plaintext)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.Handle(rec, req)
		return rec
	}

	planBody := `{"mode":"natural_language","cluster":"prod-east","instance":"xct","message":"把 xct 收窄为应用运维权限，禁止查看 Secret"}`
	rec := doPlan(handler, planBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("transient busy should recover with 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var plan k8sRBACPlanResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	if !plan.DryRunOK || plan.Controller.Self || plan.Controller.Instance != "admin" {
		t.Fatalf("expected dry_run_ok=true with non-self controller admin, got %+v", plan)
	}
	if ctrlCalls != 3 || dryRunCalls != 2 {
		t.Fatalf("expected retry counts ctrl=3 dryRun=2, got ctrl=%d dryRun=%d", ctrlCalls, dryRunCalls)
	}

	// Case 2: Persistent "target busy" on non-self controller MUST return 503 controller_target_busy,
	// NEVER flip controller to Self=true or return misleading 400 rbac_self_mutation_blocked.
	busyHandler := newK8sRBACHandler(f.hub)
	busyHandler.busyBackoffs = []time.Duration{time.Millisecond, time.Millisecond}
	busyHandler.runShell = func(_ context.Context, _, _, sessionID, _ string) (string, error) {
		if sessionID == "k8s-rbac-inspect" {
			return k8sRBACJSONStartMark + string(targetProbeJSON) + k8sRBACJSONEndMark, nil
		}
		return "", errors.New("target busy: active operation op_long")
	}
	busyRec := doPlan(busyHandler, planBody)
	if busyRec.Code != http.StatusServiceUnavailable || !strings.Contains(busyRec.Body.String(), "controller_target_busy") {
		t.Fatalf("persistent controller busy want 503 controller_target_busy, got %d: %s", busyRec.Code, busyRec.Body.String())
	}
	if strings.Contains(busyRec.Body.String(), "rbac_self_mutation_blocked") {
		t.Fatalf("must never misreport self-lockout when non-self controller is busy: %s", busyRec.Body.String())
	}

	// Inspect should still preserve non-self controller identity and report probe_error + warning.
	inspReq := httptest.NewRequest(http.MethodGet, "/v1/admin/k8s-rbac/inspect?cluster=prod-east&instance=xct", nil)
	inspReq.Header.Set("Authorization", "Bearer "+f.admin.Plaintext)
	inspRec := httptest.NewRecorder()
	busyHandler.Handle(inspRec, inspReq)
	if inspRec.Code != http.StatusOK {
		t.Fatalf("inspect with busy controller want 200 with warning, got %d: %s", inspRec.Code, inspRec.Body.String())
	}
	var insp k8sRBACInspectResponse
	if err := json.Unmarshal(inspRec.Body.Bytes(), &insp); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	if insp.Controller == nil || insp.Controller.Self || insp.Controller.Instance != "admin" || insp.Controller.ProbeError == "" {
		t.Fatalf("expected non-self controller admin with probe_error, got %+v", insp.Controller)
	}

	// Case 3: Invalid LLM output falls back cleanly to deterministic planner instead of returning 400.
	fallbackHandler := newK8sRBACHandler(f.hub)
	fallbackHandler.busyBackoffs = []time.Duration{time.Millisecond}
	fallbackHandler.runShell = func(_ context.Context, _, _, sessionID, _ string) (string, error) {
		switch sessionID {
		case "k8s-rbac-inspect":
			return k8sRBACJSONStartMark + string(targetProbeJSON) + k8sRBACJSONEndMark, nil
		case "k8s-rbac-ctrl":
			return k8sRBACJSONStartMark + string(ctrlProbeJSON) + k8sRBACJSONEndMark, nil
		case "k8s-rbac-apply":
			return "role.rbac.authorization.k8s.io/doops-rbac-xct-doops-agent configured (server dry run)\n", nil
		}
		return "", nil
	}
	fallbackHandler.planNLModelFn = func(_ context.Context, _ TokenAuth, _ string, _ k8sRBACInspectResponse) (string, k8sRBACSpec, string, string, error) {
		return "mutate", k8sRBACSpec{Preset: "invalid_llm_preset", Namespaces: []string{"INVALID_NS"}}, "bad llm output", "test-model", nil
	}
	fbRec := doPlan(fallbackHandler, planBody)
	if fbRec.Code != http.StatusOK {
		t.Fatalf("invalid LLM output should fall back to deterministic 200, got %d: %s", fbRec.Code, fbRec.Body.String())
	}
	var fbPlan k8sRBACPlanResponse
	if err := json.Unmarshal(fbRec.Body.Bytes(), &fbPlan); err != nil {
		t.Fatalf("decode fallback plan: %v", err)
	}
	if fbPlan.Planner != "deterministic" || !fbPlan.DryRunOK || fbPlan.Spec == nil || fbPlan.Spec.Preset != "app_ops" {
		t.Fatalf("expected deterministic fallback app_ops dry_run_ok=true, got %+v", fbPlan)
	}
}
