package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageLedgerStoreIngestQueryDetailAndStale(t *testing.T) {
	f := monitorEngineFixture(t)
	ctx := context.Background()

	// Create a non-admin user granted only cluster "demo-cluster" / "node-239".
	opTok := f.user(t, "op-zy", ScopeGrant{Cluster: "demo-cluster", Instance: "node-239"})

	// Pre-register a manual registry name on demo-cluster/node-239 via HTTP.
	f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"upsert_registry","cluster":"demo-cluster","instance":"node-239","registry":"registry.example.com","name":"示例核心 Harbor","endpoint_url":"http://harbor-core.harbor-system.svc","provider":"harbor"}`,
		http.StatusOK)

	// First discovery ingest on demo-cluster/node-239 + another cluster other/node-1.
	payload1 := &ImageDiscoveryPayload{
		ScannedAt: "2026-12-02T01:00:00Z",
		Registries: []imageDiscoveredRegistry{
			{
				Registry:        "registry.example.com",
				EndpointURL:     "http://harbor-core.harbor-system.svc",
				Name:            "Auto Name Should Not Overwrite",
				Provider:        "harbor",
				HarborVersion:   "v2.5.6",
				TLSInsecure:     true,
				AutoDiscovered:  true,
				ScanStatus:      "ok",
				ProjectCount:    2,
				RepositoryCount: 2,
				TagCount:        3,
			},
			{
				Registry:        "198.51.100.10",
				EndpointURL:     "http://198.51.100.10",
				Name:            "Harbor01 (198.51.100.10)",
				Provider:        "harbor",
				HarborVersion:   "v2.11.1",
				TLSInsecure:     true,
				AutoDiscovered:  true,
				ScanStatus:      "ok",
				ProjectCount:    1,
				RepositoryCount: 1,
				TagCount:        1,
			},
		},
		Repositories: []imageDiscoveredRepoEntry{
			{
				Registry:       "registry.example.com",
				Project:        "k8s-deploy",
				Repository:     "k8s-deploy/edu-api",
				ImageName:      "edu-api",
				ProjectPublic:  true,
				SourceKind:     "harbor",
				TagCount:       2,
				ArtifactCount:  2,
				PullCount:      120,
				TotalSizeBytes: 128000000,
				LatestTag:      "v2.1.0",
				LatestDigest:   "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LatestPushedAt: "2026-12-01T10:00:00Z",
				VulnCritical:   1,
				VulnHigh:       3,
				VulnStatus:     "scanned",
				RunningCount:   1,
				Workloads:      []ImageWorkloadRef{{Namespace: "zhiyong", Kind: "Deployment", Name: "edu-api", Tag: "v2.0.9"}},
				Tags: []ImageTagEntry{
					{Name: "v2.1.0", Digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", SizeBytes: 64000000, PushedAt: "2026-12-01T10:00:00Z", VulnCritical: 1, VulnHigh: 3, ScanStatus: "scanned"},
					{Name: "v2.0.9", Digest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", SizeBytes: 64000000, PushedAt: "2026-11-28T10:00:00Z", ScanStatus: "scanned"},
				},
			},
			{
				Registry:       "registry.example.com",
				Project:        "library",
				Repository:     "library/nginx",
				ImageName:      "nginx",
				ProjectPublic:  true,
				SourceKind:     "harbor",
				TagCount:       1,
				LatestTag:      "1.25.3",
				LatestPushedAt: "2026-11-20T00:00:00Z",
				VulnStatus:     "unscanned",
				Tags:           []ImageTagEntry{{Name: "1.25.3"}},
			},
			{
				Registry:       "198.51.100.10",
				Project:        "authx-platform",
				Repository:     "authx-platform/gateway",
				ImageName:      "gateway",
				ProjectPublic:  false,
				SourceKind:     "harbor",
				TagCount:       1,
				LatestTag:      "3.0.1",
				LatestPushedAt: "2026-12-01T08:00:00Z",
				Tags:           []ImageTagEntry{{Name: "3.0.1"}},
			},
		},
	}

	regN, repoN, err := f.store.IngestImageDiscoveryResult(ctx, "demo-cluster", "node-239", "run_1", payload1)
	if err != nil || regN != 2 || repoN != 3 {
		t.Fatalf("IngestImageDiscoveryResult = (%d, %d, %v), want (2, 3, nil)", regN, repoN, err)
	}
	// Ingest a second cluster that op-zy must NOT see.
	otherPayload := &ImageDiscoveryPayload{
		ScannedAt: "2026-12-02T01:00:00Z",
		Repositories: []imageDiscoveredRepoEntry{
			{Registry: "secret.internal", Project: "private", Repository: "private/core", ImageName: "core", SourceKind: "harbor", TagCount: 1, LatestTag: "1.0"},
		},
	}
	if _, _, err := f.store.IngestImageDiscoveryResult(ctx, "other-cluster", "other-inst", "run_2", otherPayload); err != nil {
		t.Fatalf("Ingest other cluster: %v", err)
	}

	// Verify operator only sees demo-cluster/node-239 and custom registry name was preserved.
	var opRes imageLedgerResponse
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/assets/images", "", http.StatusOK), &opRes); err != nil {
		t.Fatalf("unmarshal op ledger: %v", err)
	}
	if len(opRes.Registries) != 2 || len(opRes.Repositories) != 3 || len(opRes.Projects) != 3 {
		t.Fatalf("unexpected op ledger counts: regs=%d repos=%d projs=%d", len(opRes.Registries), len(opRes.Repositories), len(opRes.Projects))
	}
	foundPreservedName := false
	for _, r := range opRes.Registries {
		if r.Registry == "registry.example.com" {
			if r.Name != "示例核心 Harbor" {
				t.Fatalf("expected custom registry name preserved, got %q", r.Name)
			}
			if r.HarborVersion != "v2.5.6" {
				t.Fatalf("expected harbor_version updated to v2.5.6, got %q", r.HarborVersion)
			}
			foundPreservedName = true
		}
	}
	if !foundPreservedName {
		t.Fatalf("registry.example.com registry missing")
	}

	// Verify detail endpoint returns full tags[] and workloads[] for authorized repo.
	var eduRepoID string
	for _, r := range opRes.Repositories {
		if r.Repository == "k8s-deploy/edu-api" {
			eduRepoID = r.ID
			if len(r.Tags) != 0 {
				t.Fatalf("list response should omit tags unless include_tags=1, got %d", len(r.Tags))
			}
		}
	}
	if eduRepoID == "" {
		t.Fatal("edu-api repo missing")
	}
	var detailEnvelope struct {
		Repository ImageRepositoryRecord `json:"repository"`
	}
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/assets/images?repo_id="+eduRepoID, "", http.StatusOK), &detailEnvelope); err != nil {
		t.Fatalf("unmarshal repo detail: %v", err)
	}
	detail := detailEnvelope.Repository
	if len(detail.Tags) != 2 || detail.Tags[0].Name != "v2.1.0" || len(detail.Workloads) != 1 || detail.Workloads[0].Tag != "v2.0.9" {
		t.Fatalf("unexpected detail tags/workloads: %+v", detail)
	}

	// Operator cannot read detail of other-cluster repo -> 403.
	var adminRes imageLedgerResponse
	if err := json.Unmarshal(f.http(t, f.admin, http.MethodGet, "/v1/assets/images?cluster=other-cluster", "", http.StatusOK), &adminRes); err != nil || len(adminRes.Repositories) != 1 {
		t.Fatalf("admin query other-cluster: %v, len=%d", err, len(adminRes.Repositories))
	}
	otherRepoID := adminRes.Repositories[0].ID
	f.http(t, opTok, http.MethodGet, "/v1/assets/images?repo_id="+otherRepoID, "", http.StatusForbidden)

	// Second scan drops library/nginx -> must be marked stale=1, not deleted.
	payload2 := &ImageDiscoveryPayload{
		ScannedAt:  "2026-12-02T02:00:00Z",
		Registries: payload1.Registries,
		Repositories: []imageDiscoveredRepoEntry{
			payload1.Repositories[0],
			payload1.Repositories[2],
		},
	}
	if _, _, err := f.store.IngestImageDiscoveryResult(ctx, "demo-cluster", "node-239", "run_3", payload2); err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	var activeRes imageLedgerResponse
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/assets/images", "", http.StatusOK), &activeRes); err != nil {
		t.Fatalf("unmarshal active ledger: %v", err)
	}
	if len(activeRes.Repositories) != 2 {
		t.Fatalf("expected 2 non-stale repos after vanish, got %d", len(activeRes.Repositories))
	}
	var withStale imageLedgerResponse
	if err := json.Unmarshal(f.http(t, opTok, http.MethodGet, "/v1/assets/images?include_stale=1", "", http.StatusOK), &withStale); err != nil || len(withStale.Repositories) != 3 || withStale.Summary.StaleReposTotal != 1 {
		t.Fatalf("expected 3 total repos with 1 stale, got repos=%d stale=%d err=%v", len(withStale.Repositories), withStale.Summary.StaleReposTotal, err)
	}
}

func TestImageLedgerHTTPCRUDAuthAndCredentialBoundary(t *testing.T) {
	f := monitorEngineFixture(t)
	opTok := f.user(t, "op-limited", ScopeGrant{Cluster: "unrelated", Instance: "node-1"})
	grantedOpTok := f.user(t, "op-granted", ScopeGrant{Cluster: "demo-cluster", Instance: "node-239"})

	// Non-admin without grant AND non-admin even WITH grant on demo-cluster/node-239
	// must both receive 403 on all image-ledger write actions (registry CRUD, scan, schedules).
	for _, tok := range []CreatedToken{opTok, grantedOpTok} {
		f.http(t, tok, http.MethodPost, "/v1/assets/images",
			`{"action":"upsert_registry","cluster":"demo-cluster","instance":"node-239","registry":"registry.example.com","endpoint_url":"http://harbor-core.harbor-system.svc"}`,
			http.StatusForbidden)
		f.http(t, tok, http.MethodPost, "/v1/assets/images",
			`{"action":"scan","cluster":"demo-cluster","instance":"node-239"}`,
			http.StatusForbidden)
		f.http(t, tok, http.MethodPost, "/v1/assets/images",
			`{"action":"scan"}`,
			http.StatusForbidden)
		f.http(t, tok, http.MethodPost, "/v1/assets/images",
			`{"action":"upsert_schedule","schedule_name":"s1","interval_seconds":3600}`,
			http.StatusForbidden)
	}

	// Admin cannot save inline credentials in endpoint_url or credential_name.
	f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"upsert_registry","cluster":"demo-cluster","instance":"node-239","registry":"registry.example.com","endpoint_url":"https://admin:SecretPass123@registry.example.com"}`,
		http.StatusBadRequest)
	f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"upsert_registry","cluster":"demo-cluster","instance":"node-239","registry":"registry.example.com","credential_name":"nonexistent-cred"}`,
		http.StatusBadRequest)

	// Admin can create registry source + auto-scan schedule, then query & delete both.
	createReg := f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"upsert_registry","cluster":"demo-cluster","instance":"node-239","registry":"198.51.100.10","name":"Harbor01","endpoint_url":"http://198.51.100.10","provider":"harbor"}`,
		http.StatusOK)
	var regResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createReg, &regResp); err != nil || regResp.ID == "" {
		t.Fatalf("create registry response: %s", string(createReg))
	}

	// Install the external Harbor discovery skill (moved from core builtin to plugins/harbor) before creating its auto-scan schedule.
	f.http(t, f.admin, http.MethodPost, "/v1/skills",
		`{"slug":"image-registry-discovery","name":"镜像与 Harbor 资产发现","description":"Harbor discovery","scope":"system","category":"inspection","enabled":true,"skill_md":"---\nname: Harbor\ndescription: Harbor discovery\n---\n# Harbor","files":[]}`,
		http.StatusOK)

	createSched := f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"upsert_schedule","schedule_name":"示例 Harbor 定时扫描","scope_mode":"targets","targets":[{"cluster":"demo-cluster","instance":"node-239"}],"interval_seconds":21600}`,
		http.StatusOK)
	var schedResp struct {
		Schedule struct {
			ID     string   `json:"id"`
			Skills []string `json:"skills"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal(createSched, &schedResp); err != nil || schedResp.Schedule.ID == "" {
		t.Fatalf("create schedule response: %s", string(createSched))
	}
	if len(schedResp.Schedule.Skills) != 1 || schedResp.Schedule.Skills[0] != imageDiscoverySkillSlug {
		t.Fatalf("expected schedule skill %s, got %+v", imageDiscoverySkillSlug, schedResp.Schedule.Skills)
	}

	// GET returns both the created registry and the schedule.
	getRaw := f.http(t, f.admin, http.MethodGet, "/v1/assets/images", "", http.StatusOK)
	var ledger imageLedgerResponse
	if err := json.Unmarshal(getRaw, &ledger); err != nil {
		t.Fatalf("unmarshal GET /v1/assets/images: %v", err)
	}
	if len(ledger.Registries) != 1 || len(ledger.Schedules) != 1 {
		t.Fatalf("expected 1 registry & 1 schedule, got regs=%d scheds=%d", len(ledger.Registries), len(ledger.Schedules))
	}

	// ResolveImageDiscoveryEnvForTarget returns metadata JSON containing 198.51.100.10.
	env := f.store.ResolveImageDiscoveryEnvForTarget(context.Background(), "demo-cluster", "node-239")
	if !strings.Contains(env["DOOPS_IMAGE_REGISTRY_SOURCES"], "198.51.100.10") {
		t.Fatalf("expected DOOPS_IMAGE_REGISTRY_SOURCES to contain 198.51.100.10, got %+v", env)
	}

	// Granted non-admin still cannot delete registries, repositories, or schedules.
	f.http(t, grantedOpTok, http.MethodPost, "/v1/assets/images",
		`{"action":"delete_schedule","schedule_id":"`+schedResp.Schedule.ID+`"}`, http.StatusForbidden)
	f.http(t, grantedOpTok, http.MethodPost, "/v1/assets/images",
		`{"action":"delete_registry","id":"`+regResp.ID+`","delete_repositories":true}`, http.StatusForbidden)
	f.http(t, grantedOpTok, http.MethodPost, "/v1/assets/images",
		`{"action":"delete_repository","repo_id":"repo_any"}`, http.StatusForbidden)

	f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"delete_schedule","schedule_id":"`+schedResp.Schedule.ID+`"}`, http.StatusOK)
	f.http(t, f.admin, http.MethodPost, "/v1/assets/images",
		`{"action":"delete_registry","id":"`+regResp.ID+`","delete_repositories":true}`, http.StatusOK)
}

func TestImageLedgerLosslessTrailerExtraction(t *testing.T) {
	payload := ImageDiscoveryPayload{
		ScannedAt: "2026-12-02T03:00:00Z",
		Registries: []imageDiscoveredRegistry{
			{Registry: "registry.example.com", EndpointURL: "http://harbor-core.harbor-system.svc", HarborVersion: "v2.5.6", ScanStatus: "ok"},
		},
		Repositories: []imageDiscoveredRepoEntry{
			{Registry: "registry.example.com", Project: "zhiyong", Repository: "zhiyong/course-api", ImageName: "course-api", SourceKind: "harbor", TagCount: 2, LatestTag: "sha-abc123", Tags: []ImageTagEntry{{Name: "sha-abc123"}, {Name: "sha-def456"}}},
		},
	}
	rawJSON, _ := json.Marshal(payload)
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	_, _ = zw.Write(rawJSON)
	_ = zw.Close()

	combined := "## Report\n\n```json\n{\"status\":\"pass\"}\n```\n" +
		imageLedgerGZPrefix + base64.StdEncoding.EncodeToString(gzBuf.Bytes()) + imageLedgerGZSuffix + "\n"

	cleaned, decoded := extractImageLedgerTrailer(combined)
	if strings.Contains(cleaned, imageLedgerGZPrefix) {
		t.Fatalf("trailer was not stripped from cleaned output")
	}
	if decoded == nil || len(decoded.Repositories) != 1 || len(decoded.Repositories[0].Tags) != 2 {
		t.Fatalf("unexpected decoded trailer payload: %+v", decoded)
	}
}

func TestImageDiscoveryScriptAgainstMockHarborAndCanaryRedaction(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	const canaryUser = "robot$doops-canary"
	const canarySecret = "DOOPS_CANARY_HARBOR_SECRET_99421"
	expectedAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(canaryUser+":"+canarySecret))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		authed := r.Header.Get("Authorization") == expectedAuth
		switch r.URL.Path {
		case "/api/v2.0/systeminfo":
			_, _ = w.Write([]byte(`{"harbor_version":"v2.11.1-mock","auth_mode":"db_auth"}`))
		case "/api/v2.0/projects":
			projects := []map[string]any{
				{"name": "public-apps", "repo_count": 1, "metadata": map[string]string{"public": "true"}},
			}
			if authed {
				projects = append(projects, map[string]any{
					"name": "private-core", "repo_count": 1, "metadata": map[string]string{"public": "false"},
				})
			}
			_ = json.NewEncoder(w).Encode(projects)
		case "/api/v2.0/projects/public-apps/repositories":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "public-apps/portal", "artifact_count": 1, "pull_count": 42, "update_time": "2026-12-01T10:00:00Z"},
			})
		case "/api/v2.0/projects/private-core/repositories":
			if !authed {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"name": "private-core/team/billing-api", "artifact_count": 2, "pull_count": 88, "update_time": "2026-12-02T01:00:00Z"},
			})
		case "/api/v2.0/projects/public-apps/repositories/portal/artifacts":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"digest":    "sha256:1111111111111111111111111111111111111111111111111111111111111111",
					"size":      32000000,
					"push_time": "2026-12-01T10:00:00Z",
					"tags":      []map[string]any{{"name": "v1.4.0", "push_time": "2026-12-01T10:00:00Z"}},
				},
			})
		default:
			// Double-encoded nested repo path: raw path has %252F, decoded URL.Path has %2F.
			if strings.HasPrefix(r.URL.Path, "/api/v2.0/projects/private-core/repositories/") && strings.HasSuffix(r.URL.Path, "/artifacts") {
				if !authed {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"digest":      "sha256:2222222222222222222222222222222222222222222222222222222222222222",
						"size":        65000000,
						"push_time":   "2026-12-02T01:00:00Z",
						"extra_attrs": map[string]any{"os": "linux", "architecture": "amd64"},
						"tags":        []map[string]any{{"name": "v3.2.1", "push_time": "2026-12-02T01:00:00Z"}},
						"scan_overview": map[string]any{
							"application/vnd.security.vulnerability.report; version=1.1": map[string]any{
								"scan_status": "Success",
								"summary": map[string]any{
									"summary": map[string]any{"Critical": 2, "High": 5, "Medium": 7, "Low": 12},
								},
							},
						},
					},
				})
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Write synthetic managed registry authfile pointing at mock HTTPS server host.
	host := strings.TrimPrefix(srv.URL, "https://")
	tmpDir := t.TempDir()
	authFile := filepath.Join(tmpDir, "config.json")
	authDoc, _ := json.Marshal(map[string]any{
		"auths": map[string]any{
			host: map[string]any{
				"auth": base64.StdEncoding.EncodeToString([]byte(canaryUser + ":" + canarySecret)),
			},
		},
	})
	if err := os.WriteFile(authFile, authDoc, 0600); err != nil {
		t.Fatalf("write authfile: %v", err)
	}

	sourcesJSON, _ := json.Marshal([]map[string]any{{
		"registry":     host,
		"endpoint_url": srv.URL,
		"name":         "Mock Harbor",
		"provider":     "harbor",
		"tls_insecure": true,
	}})

	scriptPath := filepath.Join("..", "..", "..", "..", "plugins", "harbor", "scripts", "inspect.sh")
	cmd := exec.Command("sh", scriptPath)
	cmd.Env = append(os.Environ(),
		"DOOPS_TARGET_CLUSTER=doops-demo-cluster",
		"DOOPS_TARGET_INSTANCE=node-239",
		"DOOPS_INPUT_SCAN_HARBOR=true",
		"DOOPS_INPUT_SCAN_RUNTIME=false",
		"DOOPS_REGISTRY_AUTHFILE="+authFile,
		"DOOPS_IMAGE_REGISTRY_SOURCES="+string(sourcesJSON),
	)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect.sh failed: %v\noutput:\n%s", err, string(outBytes))
	}
	rawOut := string(outBytes)

	// Red line: synthetic canary secret or username MUST NEVER appear anywhere in output.
	if strings.Contains(rawOut, canarySecret) || strings.Contains(rawOut, canaryUser) || strings.Contains(rawOut, expectedAuth) {
		t.Fatalf("CREDENTIAL LEAK DETECTED in inspect.sh output!")
	}

	cleaned, trailer := extractImageLedgerTrailer(rawOut)
	parsed := extractInspectionArtifact(cleaned, "镜像发现", "delivery")
	payload := trailer
	if payload == nil {
		payload = parseImageDiscoveryPayloadFromArtifact(parsed.JSON)
	}
	if payload == nil {
		t.Fatalf("failed to parse discovery payload from output:\n%s", rawOut)
	}
	if len(payload.Registries) != 1 || payload.Registries[0].HarborVersion != "v2.11.1-mock" {
		t.Fatalf("unexpected registries: %+v", payload.Registries)
	}
	if len(payload.Repositories) != 2 {
		t.Fatalf("expected 2 repos (public + authenticated private), got %d: %+v", len(payload.Repositories), payload.Repositories)
	}

	foundPrivate := false
	for _, r := range payload.Repositories {
		if r.Project == "private-core" && r.ImageName == "team/billing-api" {
			foundPrivate = true
			if r.ProjectPublic {
				t.Fatalf("expected private-core project_public=false")
			}
			if r.LatestTag != "v3.2.1" || r.VulnCritical != 2 || r.VulnHigh != 5 || r.VulnStatus != "scanned" {
				t.Fatalf("unexpected private repo metadata: %+v", r)
			}
			if len(r.Tags) != 1 || r.Tags[0].OS != "linux" || r.Tags[0].Arch != "amd64" {
				t.Fatalf("unexpected private repo tags: %+v", r.Tags)
			}
		}
	}
	if !foundPrivate {
		t.Fatalf("private nested repo private-core/team/billing-api not discovered: %+v", payload.Repositories)
	}

	// Ingest script output into GatewayStore and verify end-to-end DB persistence.
	f := monitorEngineFixture(t)
	regN, repoN, err := f.store.IngestImageDiscoveryResult(context.Background(), "doops-demo-cluster", "node-239", "run_mock", payload)
	if err != nil || regN != 1 || repoN != 2 {
		t.Fatalf("IngestImageDiscoveryResult = (%d, %d, %v), want (1, 2, nil)", regN, repoN, err)
	}
}

func TestBuildSkillEntrypointCommandForwardsCatalogAndUserInputs(t *testing.T) {
	cmd := buildSkillEntrypointCommand(
		platformSkillRecord{Slug: "image-registry-discovery"},
		"scripts/inspect.sh",
		monitorTargetRef{Cluster: "demo-cluster", Instance: "node-1"},
		"run_img_1",
		map[string]string{
			"SCAN_HARBOR":       "true",
			"MAX_TAGS_PER_REPO": "15",
			"bad;key":           "ignored",
		},
		map[string]string{
			"DOOPS_IMAGE_REGISTRY_SOURCES":    `[{"registry":"registry.example.com"}]`,
			"DOOPS_IMAGE_SCAN_BUDGET_SECONDS": "42",
			"DOOPS_TARGET_CLUSTER":            "spoofed",
			"bad;key":                         "ignored",
		},
	)
	for _, want := range []string{
		`export DOOPS_TARGET_CLUSTER='demo-cluster'`,
		`export DOOPS_TARGET_INSTANCE='node-1'`,
		`export DOOPS_IMAGE_SCAN_BUDGET_SECONDS='42'`,
		`export DOOPS_INPUT_SCAN_HARBOR='true'`,
		`export DOOPS_INPUT_MAX_TAGS_PER_REPO='15'`,
		`export DOOPS_IMAGE_REGISTRY_SOURCES='[{"registry":"registry.example.com"}]'`,
		`exec sh "$dir"/'scripts/inspect.sh'`,
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "bad;key") || strings.Contains(cmd, "ignored") || strings.Contains(cmd, "spoofed") {
		t.Fatalf("unsafe or spoofed env key leaked into command: %s", cmd)
	}
}
