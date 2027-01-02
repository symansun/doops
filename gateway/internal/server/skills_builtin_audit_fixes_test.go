package server

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestSkillsBuiltinAuditFixes(t *testing.T) {
	allSlugs := []string{
		"dosecurity-surface",
		"host-security",
		"inspect-app-web",
		"inspect-host",
		"inspect-k8s-cluster",
		"machine-workload-discovery",
	}

	t.Run("manifests_parse_cleanly_inputs_aligned_and_scripts_valid", func(t *testing.T) {
		inputEnvRe := regexp.MustCompile(`DOOPS_INPUT_([A-Z][A-Z0-9_]*)`)
		// host-security retains legacy DOOPS_INPUT_ALLOWLIST_* read fallback alongside catalog_schemas.
		legacyCompatInputs := map[string]map[string]bool{
			"host-security": {
				"ALLOWLIST_PROCESSES": true,
				"ALLOWLIST_PORTS":     true,
			},
		}

		for _, slug := range allSlugs {
			yamlPath := builtinSkillDiskPath(slug, "plugin.yaml")
			rawYAML, err := os.ReadFile(yamlPath)
			if err != nil {
				t.Fatalf("%s: read plugin.yaml: %v", slug, err)
			}
			manifest, _, err := parseSkillUIManifestYAML(slug, string(rawYAML))
			if err != nil {
				t.Fatalf("%s: parseSkillUIManifestYAML failed: %v", slug, err)
			}
			if len(manifest.UI.Inputs) > maxPluginInputs {
				t.Fatalf("%s: inputs=%d exceeds max=%d", slug, len(manifest.UI.Inputs), maxPluginInputs)
			}
			declaredInputs := make(map[string]SkillPluginInput, len(manifest.UI.Inputs))
			for _, inp := range manifest.UI.Inputs {
				if inp.Type == "text" {
					t.Fatalf("%s: forbidden text input %q", slug, inp.Key)
				}
				declaredInputs[inp.Key] = inp
			}

			scriptPath := builtinSkillDiskPath(slug, "scripts", "inspect.sh")
			scriptBytes, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("%s: read inspect.sh: %v", slug, err)
			}
			scriptText := string(scriptBytes)
			pyPath := builtinSkillDiskPath(slug, "scripts", "collect.py")
			if pyBytes, pyErr := os.ReadFile(pyPath); pyErr == nil {
				scriptText += "\n" + string(pyBytes)
			}
			fbPath := builtinSkillDiskPath(slug, "scripts", "fallback.sh")
			if fbBytes, fbErr := os.ReadFile(fbPath); fbErr == nil {
				if out, err := exec.Command("sh", "-n", fbPath).CombinedOutput(); err != nil {
					t.Fatalf("%s: fallback.sh sh -n failed: %v\n%s", slug, err, string(out))
				}
				scriptText += "\n" + string(fbBytes)
			}
			if strings.Contains(scriptText, "text=True") {
				t.Fatalf("%s: inspect scripts use Python 3.7+ text=True", slug)
			}
			if out, err := exec.Command("sh", "-n", scriptPath).CombinedOutput(); err != nil {
				t.Fatalf("%s: sh -n failed: %v\n%s", slug, err, string(out))
			}

			var machine inventoryMachine
			machine.AssetID = "srv-check"
			machine.Name = "node-check"
			machine.Cluster = "c1"
			machine.Instance = "i1"
			if _, err := encodeSSHScriptCommand(scriptText, machine, "run_check", nil); err != nil {
				t.Fatalf("%s: encodeSSHScriptCommand exceeded SSH budget: %v", slug, err)
			}

			for _, m := range inputEnvRe.FindAllStringSubmatch(scriptText, -1) {
				key := m[1]
				if _, ok := declaredInputs[key]; !ok {
					if legacyCompatInputs[slug][key] {
						continue
					}
					t.Errorf("%s: scripts/inspect.sh reads undeclared DOOPS_INPUT_%s", slug, key)
				}
			}

			switch slug {
			case "host-security":
				if len(manifest.CatalogSchemas) < 2 {
					t.Fatalf("host-security expected 2 catalog_schemas (allowlist_processes, allowlist_ports), got %d", len(manifest.CatalogSchemas))
				}
				envs := map[string]bool{}
				for _, sc := range manifest.CatalogSchemas {
					envs[sc.EnvVar] = true
				}
				if !envs["DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS"] || !envs["DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS"] {
					t.Fatalf("host-security catalog_schemas missing expected env vars: %+v", envs)
				}
			case "inspect-host":
				zw, ok := declaredInputs["ZOMBIE_WARN"]
				if !ok || zw.Default != float64(5) {
					t.Fatalf("inspect-host ZOMBIE_WARN default = %#v, want 5", zw)
				}
				for _, reqKey := range []string{"REF_EPOCH_MS", "DISK_IO_WARN_MS", "DISK_IO_CRIT_MS", "GPU_MEM_WARN", "GPU_MEM_CRIT", "GPU_TEMP_WARN", "GPU_TEMP_CRIT"} {
					if _, ok := declaredInputs[reqKey]; !ok {
						t.Errorf("inspect-host plugin.yaml missing declared input %s", reqKey)
					}
				}
			case "inspect-k8s-cluster":
				if _, ok := declaredInputs["REF_EPOCH_MS"]; !ok {
					t.Errorf("inspect-k8s-cluster plugin.yaml missing declared input REF_EPOCH_MS")
				}
			case "dosecurity-surface":
				for _, reqKey := range []string{"MAX_URLS", "DEADLINE_SEC"} {
					if _, ok := declaredInputs[reqKey]; !ok {
						t.Errorf("dosecurity-surface plugin.yaml missing declared input %s", reqKey)
					}
				}
			}
		}
	})

	t.Run("host_security_uid0_never_leaks_args_supports_plugin_allowlist_and_busybox_fallback", func(t *testing.T) {
		scriptPath := builtinSkillDiskPath("host-security", "scripts", "inspect.sh")

		// 1. Python main path: UID=0 related process has secret canary in args -> must NOT leak; only pid/comm/exe emitted.
		if _, err := exec.LookPath("python3"); err == nil {
			dir := t.TempDir()
			etcDir := filepath.Join(dir, "etc")
			varDir := filepath.Join(dir, "var")
			procDir := filepath.Join(dir, "proc")
			for _, p := range []string{etcDir, filepath.Join(varDir, "log"), filepath.Join(procDir, "4410")} {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			_ = os.WriteFile(filepath.Join(etcDir, "passwd"), []byte("root:x:0:0:root:/root:/bin/bash\nopsadmin:x:0:0:Ops:/home/opsadmin:/bin/bash\n"), 0o644)
			_ = os.Symlink("/usr/bin/mysql", filepath.Join(procDir, "4410", "exe"))
			const canaryPy = "CANARY_UID0_ARGS_SECRET_9911"
			writeFakeBin(t, dir, "ps", fmt.Sprintf(`cat <<'EOF'
4410 1 mysql 0.2 2048 120 mysql -u opsadmin -p%s --host 10.0.0.2
4411 1 custom_worker 0.2 2048 120 /tmp/custom_worker
EOF`, canaryPy))
			writeFakeBin(t, dir, "ss", `
if echo "$*" | grep -q "established"; then
  echo ""
else
  echo "0 128 0.0.0.0:8118 0.0.0.0:*"
fi`)

			payload := runSkillWithFakeBin(t, scriptPath, dir,
				"DOOPS_INPUT_CHECK_UPDATES=false",
				"DOOPS_SEC_CHECK_DOCKER=false",
				"DOOPS_SEC_PROC_ROOT="+procDir,
				"DOOPS_SEC_ETC_ROOT="+etcDir,
				"DOOPS_SEC_VAR_ROOT="+varDir,
				"DOOPS_SEC_ROOT_HOME="+filepath.Join(dir, "root"),
				"DOOPS_SEC_OPT_ROOT="+filepath.Join(dir, "opt"),
				"DOOPS_SEC_SYSTEMD_ROOTS="+filepath.Join(dir, "systemd"),
				`DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS_JSON=[{"comm":"custom_worker"}]`,
				`DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS_JSON=[{"port":"8118"}]`,
			)
			rawJSON, _ := json.Marshal(payload)
			if strings.Contains(string(rawJSON), canaryPy) {
				t.Fatalf("UID=0 ps args canary leaked into host-security output: %s", string(rawJSON))
			}
			st, detail := checkStatusByID(t, payload, "sec.persistence")
			if st != "info" || !strings.Contains(detail, "mysql(pid=4410, exe=/usr/bin/mysql)") {
				t.Fatalf("sec.persistence = %q (%s), want info with mysql(pid=4410, exe=/usr/bin/mysql)", st, detail)
			}
			if pst, pdt := checkStatusByID(t, payload, "sec.process"); pst != "pass" || strings.Contains(pdt, "custom_worker") {
				t.Fatalf("DOOPS_PLUGIN_HOSTSEC_ALLOW_PROCS_JSON failed to allowlist custom_worker: %q (%s)", pst, pdt)
			}
			if prst, prdt := checkStatusByID(t, payload, "sec.proxy"); prst != "pass" || strings.Contains(prdt, "8118") {
				t.Fatalf("DOOPS_PLUGIN_HOSTSEC_ALLOW_PORTS_JSON failed to allowlist port 8118: %q (%s)", prst, prdt)
			}
			for _, m := range payload["metrics"].([]any) {
				mm := m.(map[string]any)
				if mm["key"] == "sec_ssh_issues" {
					t.Fatalf("undeclared metric sec_ssh_issues must not be emitted")
				}
			}
		}

		// 2. BusyBox POSIX sh fallback WITHOUT python3 and WITHOUT paste:
		//    (a) UID=0 args secret must not leak; expected KPI keys emitted; no paste needed.
		//    (b) Empty ps output must emit coverage_gap instead of fake "0 个/pass".
		makeMinimalBin := func(t *testing.T, psBody string) (string, string, string) {
			t.Helper()
			dir := t.TempDir()
			binDir := filepath.Join(dir, "bin")
			etcDir := filepath.Join(dir, "etc")
			procDir := filepath.Join(dir, "proc")
			_ = os.MkdirAll(binDir, 0o755)
			_ = os.MkdirAll(filepath.Join(etcDir, "ssh"), 0o755)
			_ = os.MkdirAll(filepath.Join(procDir, "601"), 0o755)
			_ = os.Symlink("/usr/bin/mysql", filepath.Join(procDir, "601", "exe"))
			_ = os.WriteFile(filepath.Join(etcDir, "passwd"), []byte("root:x:0:0::/root:/bin/sh\nops.admin:x:0:0::/home/ops:/bin/sh\n"), 0o644)
			// Explicitly omit python3 AND paste!
			for _, tool := range []string{"sh", "cat", "grep", "awk", "sed", "tr", "head", "wc", "printf", "readlink", "hostname"} {
				if p, err := exec.LookPath(tool); err == nil {
					_ = os.Symlink(p, filepath.Join(binDir, tool))
				}
			}
			writeFakeBin(t, binDir, "ps", psBody)
			return binDir, etcDir, procDir
		}

		const canarySh = "CANARY_SH_UID0_SECRET_8822"
		binDir, etcDir, procDir := makeMinimalBin(t, fmt.Sprintf(`printf '601 mysql mysql -u ops.admin -p%s\n'`, canarySh))
		cmd := exec.Command("/bin/sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + binDir,
			"DOOPS_SEC_ETC_ROOT=" + etcDir,
			"DOOPS_SEC_PROC_ROOT=" + procDir,
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("host-security BusyBox sh fallback without paste failed: %v\n%s", err, string(out))
		}
		if strings.Contains(string(out), canarySh) {
			t.Fatalf("UID=0 args canary leaked in POSIX sh fallback:\n%s", string(out))
		}
		fbPayload := extractInspectJSON(t, string(out))
		if _, dt := checkStatusByID(t, fbPayload, "sec.persistence"); !strings.Contains(dt, "mysql(pid=601, exe=/usr/bin/mysql)") {
			t.Fatalf("expected pid/comm/exe in sh fallback sec.persistence, got %q", dt)
		}
		metricKeys := map[string]bool{}
		for _, m := range fbPayload["metrics"].([]any) {
			metricKeys[m.(map[string]any)["key"].(string)] = true
		}
		if !metricKeys["sec_confirmed_risks"] || metricKeys["sec_ssh_issues"] {
			t.Fatalf("unexpected sh fallback metric keys: %+v", metricKeys)
		}

		// Subcase (b): empty ps output -> coverage_gap (not fake pass)
		binDir2, etcDir2, procDir2 := makeMinimalBin(t, `exit 1`)
		cmd2 := exec.Command("/bin/sh", scriptPath)
		cmd2.Env = []string{
			"PATH=" + binDir2,
			"DOOPS_SEC_ETC_ROOT=" + etcDir2,
			"DOOPS_SEC_PROC_ROOT=" + procDir2,
		}
		out2, err := cmd2.CombinedOutput()
		if err != nil {
			t.Fatalf("host-security empty-ps fallback failed: %v\n%s", err, string(out2))
		}
		fbEmpty := extractInspectJSON(t, string(out2))
		for _, cid := range []string{"sec.mining", "sec.process"} {
			var found map[string]any
			for _, raw := range fbEmpty["checks"].([]any) {
				if m := raw.(map[string]any); m["id"] == cid {
					found = m
				}
			}
			if found == nil || found["status"] != "info" || found["signal_class"] != "coverage_gap" {
				t.Fatalf("empty ps %s = %#v, want info/coverage_gap", cid, found)
			}
		}
		var ctxDoc monitorArtifactContextSnippet
		rawEmpty, _ := json.Marshal(fbEmpty)
		if err := json.Unmarshal(rawEmpty, &ctxDoc); err != nil {
			t.Fatalf("unmarshal sh fallback into monitorArtifactContextSnippet: %v", err)
		}
		hasProcGap := false
		for _, g := range ctxDoc.CoverageGaps {
			if g.Module == "process" {
				hasProcGap = true
			}
		}
		if !hasProcGap {
			t.Fatalf("expected process coverage_gap when ps is empty, got %+v", ctxDoc.CoverageGaps)
		}
	})

	t.Run("machine_workload_discovery_redacts_secrets_and_emits_structured_coverage_gaps", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}
		scriptPath := builtinSkillDiskPath("machine-workload-discovery", "scripts", "inspect.sh")
		dir := t.TempDir()
		nginxDir := filepath.Join(dir, "nginx")
		_ = os.MkdirAll(nginxDir, 0o755)

		const canaryProxy = "CANARY_PROXY_PASS_404"
		const canaryDB = "CANARY_DB_PASS_101"
		const canaryAPI = "CANARY_API_KEY_202"
		const canaryHF = "CANARY_HF_TOKEN_303"

		nginxConf := fmt.Sprintf(`server {
    server_name app.example.test;
    location / {
        proxy_pass http://svcuser:%s@10.0.0.9:8080/api;
    }
}
`, canaryProxy)
		_ = os.WriteFile(filepath.Join(nginxDir, "site.conf"), []byte(nginxConf), 0o644)

		writeFakeBin(t, dir, "ps", fmt.Sprintf(`cat <<'EOF'
7101 python3 python3 manage.py runserver DB_PASSWORD=%s OPENAI_API_KEY=%s --hf-token %s django
EOF`, canaryDB, canaryAPI, canaryHF))
		// Make docker fail so a containers coverage_gap is guaranteed to be recorded in Python path.
		writeFakeBin(t, dir, "docker", `echo "permission denied" >&2; exit 1`)
		writeFakeBin(t, dir, "nerdctl", `exit 1`)
		writeFakeBin(t, dir, "podman", `exit 1`)

		payload := runSkillWithFakeBin(t, scriptPath, dir,
			"DOOPS_INPUT_SCAN_CONTAINERS=true",
			"DOOPS_INPUT_SCAN_WEBROOTS=true",
			"DOOPS_DISCOVERY_NGINX_DIRS="+nginxDir,
		)
		rawBytes, _ := json.Marshal(payload)
		rawStr := string(rawBytes)
		for _, secret := range []string{canaryProxy, canaryDB, canaryAPI, canaryHF, "svcuser"} {
			if strings.Contains(rawStr, secret) {
				t.Fatalf("machine-workload-discovery leaked secret canary %q in output: %s", secret, rawStr)
			}
		}

		// Verify proxy_pass kept host:port after stripping userinfo.
		sites, _ := payload["sites"].([]any)
		if len(sites) == 0 {
			t.Fatalf("expected parsed nginx site in sites[], got %#v", payload["sites"])
		}
		ups, _ := sites[0].(map[string]any)["upstreams"].([]any)
		foundUpstream := false
		for _, u := range ups {
			if u == "10.0.0.9:8080" {
				foundUpstream = true
			}
		}
		if !foundUpstream {
			t.Fatalf("expected sanitized upstream 10.0.0.9:8080, got %#v", ups)
		}

		// Verify django workload evidence uses pid/comm only (no raw args).
		foundDjango := false
		for _, rawW := range payload["workloads"].([]any) {
			w := rawW.(map[string]any)
			if w["name"] == "django" {
				foundDjango = true
				ev, _ := w["evidence"].(string)
				if !strings.Contains(ev, "pid=7101 python3") || strings.Contains(ev, "manage.py") {
					t.Fatalf("django workload evidence must only emit pid/comm, got %q", ev)
				}
			}
		}
		if !foundDjango {
			t.Fatalf("expected django workload in %#v", payload["workloads"])
		}

		// Verify coverage_gaps unmarshals cleanly into Go monitorArtifactContextSnippet (objects, not strings!).
		var ctxDoc monitorArtifactContextSnippet
		if err := json.Unmarshal(rawBytes, &ctxDoc); err != nil {
			t.Fatalf("machine-workload-discovery coverage_gaps failed Go monitorArtifactContextSnippet unmarshal: %v\nraw=%s", err, rawStr)
		}
		hasContainerGap := false
		for _, g := range ctxDoc.CoverageGaps {
			if g.Module == "containers" && g.Reason != "" {
				hasContainerGap = true
			}
		}
		if !hasContainerGap {
			t.Fatalf("expected structured containers coverage_gap object, got %+v", ctxDoc.CoverageGaps)
		}
	})

	t.Run("inspect_app_web_catches_HTTPError_4xx_as_candidate_and_runs_TLS_check", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}
		scriptPath := builtinSkillDiskPath("inspect-app-web", "scripts", "inspect.sh")
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
			switch r.URL.Path {
			case "/auth":
				w.WriteHeader(http.StatusUnauthorized)
			case "/forbidden":
				w.WriteHeader(http.StatusForbidden)
			case "/missing":
				w.WriteHeader(http.StatusNotFound)
			case "/boom":
				w.WriteHeader(http.StatusBadGateway)
			default:
				w.WriteHeader(http.StatusOK)
			}
		})
		tlsSrv := httptest.NewTLSServer(handler)
		defer tlsSrv.Close()

		// Export httptest server cert so Python ssl.create_default_context() trusts it.
		certFile := filepath.Join(t.TempDir(), "test-ca.pem")
		certDER, err := x509.ParseCertificate(tlsSrv.TLS.Certificates[0].Certificate[0])
		if err != nil {
			t.Fatalf("parse test cert: %v", err)
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER.Raw})
		if err := os.WriteFile(certFile, pemBytes, 0o600); err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		writeFakeBin(t, dir, "ss", `echo 'LISTEN 0 128 0.0.0.0:443 0.0.0.0:*'`)
		writeFakeBin(t, dir, "nginx", `echo 'nginx: configuration file /etc/nginx/nginx.conf test is successful' >&2`)

		// 1. HTTPS 401/403/404 -> info/candidate + cert_days_left populated + overall pass!
		urls4xx := strings.Join([]string{tlsSrv.URL + "/auth", tlsSrv.URL + "/forbidden", tlsSrv.URL + "/missing"}, ",")
		payload4xx := runSkillWithFakeBin(t, scriptPath, dir,
			"DOOPS_INSPECT_URLS="+urls4xx,
			"SSL_CERT_FILE="+certFile,
		)
		if payload4xx["status"] != "pass" {
			t.Fatalf("4xx-only probe status = %v, want pass (checks=%#v)", payload4xx["status"], payload4xx["checks"])
		}
		eps, _ := payload4xx["endpoints"].([]any)
		if len(eps) != 3 {
			t.Fatalf("endpoints len = %d, want 3", len(eps))
		}
		wantCodes := []float64{401, 403, 404}
		for i, rawEp := range eps {
			ep := rawEp.(map[string]any)
			if ep["status_code"] != wantCodes[i] {
				t.Fatalf("ep[%d] status_code = %v, want %v (ep=%#v)", i, ep["status_code"], wantCodes[i], ep)
			}
			if ep["status"] != "info" || ep["signal_class"] != "candidate" || ep["error"] != "" {
				t.Fatalf("ep[%d] expected info/candidate with empty error, got %#v", i, ep)
			}
			if ep["cert_days_left"] == nil {
				t.Fatalf("ep[%d] TLS cert_days_left was skipped on HTTPS 4xx: %#v", i, ep)
			}
			if ep["clock_skew_sec"] == nil {
				t.Fatalf("ep[%d] Date header clock_skew_sec was skipped on 4xx: %#v", i, ep)
			}
		}

		// 2. HTTPS 502 -> critical/incident with real status_code=502!
		payload5xx := runSkillWithFakeBin(t, scriptPath, dir,
			"DOOPS_INSPECT_URLS="+tlsSrv.URL+"/boom",
			"SSL_CERT_FILE="+certFile,
		)
		if payload5xx["status"] != "critical" {
			t.Fatalf("502 probe status = %v, want critical", payload5xx["status"])
		}
		ep5 := payload5xx["endpoints"].([]any)[0].(map[string]any)
		if ep5["status_code"] != float64(502) || ep5["status"] != "critical" || ep5["signal_class"] != "incident" {
			t.Fatalf("502 endpoint = %#v, want status_code=502 critical/incident", ep5)
		}
	})

	t.Run("dosecurity_surface_clean_site_baseline_headers_do_not_inflate_risk_and_no_dead_series", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}
		scriptPath := builtinSkillDiskPath("dosecurity-surface", "scripts", "inspect.sh")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Server", "nginx/1.24.0")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<!doctype html><html><body>Clean Site</body></html>"))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		payload := runSkillWithFakeBin(t, scriptPath, t.TempDir(),
			"DOOPS_INSPECT_URLS="+srv.URL+"/",
			"DOOPS_INPUT_CHECK_DNS_TLS=false",
			"DOOPS_INPUT_REQUEST_DELAY_MS=20",
			"DOOPS_INPUT_MAX_REQUESTS=120",
		)
		if payload["status"] != "pass" {
			t.Fatalf("clean site missing only OWASP headers got status=%v, want pass (checks=%#v)", payload["status"], payload["checks"])
		}
		metricsByKey := map[string]float64{}
		for _, raw := range payload["metrics"].([]any) {
			m := raw.(map[string]any)
			if v, ok := m["value"].(float64); ok {
				metricsByKey[m["key"].(string)] = v
			}
		}
		if metricsByKey["surface_risk_total"] != 0 {
			t.Fatalf("surface_risk_total = %v on clean site with baseline headers only, want 0", metricsByKey["surface_risk_total"])
		}
		if metricsByKey["surface_missing_headers"] < 5 {
			t.Fatalf("expected >=5 missing headers recorded, got %v", metricsByKey["surface_missing_headers"])
		}
		for _, rawF := range payload["findings"].([]any) {
			f := rawF.(map[string]any)
			if f["signal_class"] != "baseline" {
				t.Fatalf("expected baseline signal_class for header/banner finding, got %#v", f)
			}
		}
		if series, _ := payload["series"].([]any); len(series) != 0 {
			t.Fatalf("expected dead unregistered dosecurity_surface series[] removed, got %#v", series)
		}
		for _, rawG := range payload["coverage_gaps"].([]any) {
			g := rawG.(map[string]any)
			if g["module"] == "nuclei-templates" {
				t.Fatalf("nuclei-templates gap should not appear when ENABLE_NUCLEI_ALLOWLIST=false")
			}
		}
	})

	t.Run("inspect_host_posix_fallback_computes_thresholds_and_emits_mem_pct_for_stage2_ai", func(t *testing.T) {
		scriptPath := builtinSkillDiskPath("inspect-host", "scripts", "inspect.sh")

		// 1. Python path: top_mem_processes emits BOTH memory_percent and mem_pct -> Go monitorArtifactContextSnippet reads real value!
		if _, err := exec.LookPath("python3"); err == nil {
			dir := t.TempDir()
			writeFakeBin(t, dir, "ps", `
if echo "$*" | grep -q "stat="; then
  printf 'S\nS\n'
else
  printf '2201 15.4 35.5 oracle\n2202 2.1 1.2 sshd\n'
fi`)
			payload := runSkillWithFakeBin(t, scriptPath, dir, "DOOPS_MACHINE_ID=srv-ssh-01")
			if payload["transport"] != "managed_ssh" {
				t.Fatalf("transport = %v, want managed_ssh when DOOPS_MACHINE_ID is set", payload["transport"])
			}
			rawBytes, _ := json.Marshal(payload)
			var ctxDoc monitorArtifactContextSnippet
			if err := json.Unmarshal(rawBytes, &ctxDoc); err != nil {
				t.Fatalf("unmarshal inspect-host into monitorArtifactContextSnippet: %v", err)
			}
			foundOracle := false
			for _, p := range ctxDoc.TopMemProcesses {
				if p.Comm == "oracle" && p.MemPct == 35.5 {
					foundOracle = true
				}
			}
			if !foundOracle {
				t.Fatalf("Go monitorArtifactContextSnippet failed to read mem_pct=35.5 for oracle: %+v", ctxDoc.TopMemProcesses)
			}
			topMem0 := payload["top_mem_processes"].([]any)[0].(map[string]any)
			if topMem0["memory_percent"] != 35.5 || topMem0["mem_pct"] != 35.5 {
				t.Fatalf("top_mem_processes[0] missing dual memory_percent/mem_pct: %#v", topMem0)
			}
		}

		// 2. POSIX sh fallback (NO python3): evaluates disk/mem/load thresholds and aligns process columns.
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		procDir := filepath.Join(dir, "proc")
		_ = os.MkdirAll(binDir, 0o755)
		_ = os.MkdirAll(procDir, 0o755)
		for _, tool := range []string{"sh", "cat", "awk", "sed", "tr", "head", "grep", "sort", "printf", "hostname", "uname", "sleep"} {
			if p, err := exec.LookPath(tool); err == nil {
				_ = os.Symlink(p, filepath.Join(binDir, tool))
			}
		}
		// Fake /proc/meminfo with 92% memory used, /proc/loadavg with 12.5 on 2 cores, fake df with 98% disk used, fake POSIX ps.
		_ = os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal:       1000000 kB\nMemAvailable:     80000 kB\n"), 0o644)
		_ = os.WriteFile(filepath.Join(procDir, "loadavg"), []byte("12.50 10.00 8.00 2/100 999\n"), 0o644)
		_ = os.WriteFile(filepath.Join(procDir, "uptime"), []byte("12345.67 23456.78\n"), 0o644)
		writeFakeBin(t, binDir, "nproc", `echo 2`)
		writeFakeBin(t, binDir, "df", `printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000000 980000 20000 98%% /\n'`)
		writeFakeBin(t, binDir, "ps", `printf '1234 45.2 22.8 oracle\n1235 12.0 3.5 nginx\n'`)

		cmd := exec.Command("/bin/sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + binDir,
			"DOOPS_HOST_PROC_ROOT=" + procDir,
			"DOOPS_TARGET_CLUSTER=c1",
			"DOOPS_TARGET_INSTANCE=legacy-host",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-host POSIX sh fallback failed: %v\n%s", err, string(out))
		}
		fb := extractInspectJSON(t, string(out))
		if fb["status"] != "critical" {
			t.Fatalf("POSIX sh fallback status = %v on 98%% disk / 92%% mem, want critical", fb["status"])
		}
		if st, _ := checkStatusByID(t, fb, "host.disk"); st != "critical" {
			t.Fatalf("POSIX sh fallback host.disk = %q, want critical", st)
		}
		if st, _ := checkStatusByID(t, fb, "host.cpu_memory"); st != "critical" {
			t.Fatalf("POSIX sh fallback host.cpu_memory = %q, want critical", st)
		}
		topCPU := fb["top_cpu_processes"].([]any)
		if len(topCPU) < 2 {
			t.Fatalf("POSIX sh fallback top_cpu_processes len = %d, want >=2", len(topCPU))
		}
		p0 := topCPU[0].(map[string]any)
		if p0["pid"] != float64(1234) || p0["comm"] != "oracle" || p0["cpu_percent"] != 45.2 || p0["memory_percent"] != 22.8 || p0["mem_pct"] != 22.8 {
			t.Fatalf("POSIX sh fallback top_cpu_processes[0] schema mismatch: %#v", p0)
		}
		rawFB, _ := json.Marshal(fb)
		var ctxFB monitorArtifactContextSnippet
		if err := json.Unmarshal(rawFB, &ctxFB); err != nil {
			t.Fatalf("unmarshal inspect-host sh fallback into monitorArtifactContextSnippet: %v", err)
		}
		if len(ctxFB.TopMemProcesses) == 0 || ctxFB.TopMemProcesses[0].Comm != "oracle" || ctxFB.TopMemProcesses[0].MemPct != 22.8 {
			t.Fatalf("POSIX sh fallback TopMemProcesses mismatch: %+v", ctxFB.TopMemProcesses)
		}
	})

	t.Run("inspect_k8s_cluster_overall_from_all_checks_proxy_gap_and_namespace_usage", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}
		scriptPath := builtinSkillDiskPath("inspect-k8s-cluster", "scripts", "inspect.sh")
		nodesJSON := `{"items":[{"metadata":{"name":"node-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`

		// Build 25 Warning events to trip k8s.events (>20 -> warning).
		var evItems []string
		for i := 0; i < 25; i++ {
			evItems = append(evItems, fmt.Sprintf(`{"metadata":{"name":"ev-%d"},"type":"Warning"}`, i))
		}
		eventsJSON := `{"items":[` + strings.Join(evItems, ",") + `]}`

		shim := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get events"*) printf '%%s\n' '%s' ;;
  *"/proxy/stats/summary"*) echo 'Error from server (Forbidden): nodes/proxy is forbidden' >&2; exit 1 ;;
  *"top nodes"*) echo 'node-1 100m 5%% 512Mi 10%%' ;;
  *"top pods"*) echo 'default app-1 20m 64Mi' ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, eventsJSON)

		dir := t.TempDir()
		writeFakeBin(t, dir, "kubectl", shim)
		cmd := exec.Command("sh", scriptPath)
		cmd.Env = []string{
			"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=c1",
			"DOOPS_TARGET_INSTANCE=k8s-1",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster failed: %v\n%s", err, string(out))
		}
		parsed := extractInspectionArtifact(string(out), "inspect-k8s-cluster", "inspection")
		var doc map[string]any
		if err := json.Unmarshal(parsed.JSON, &doc); err != nil {
			t.Fatalf("unmarshal k8s JSON: %v", err)
		}
		if doc["status"] != "warning" {
			t.Fatalf("overall status = %v when k8s.events has 25 warnings, want warning", doc["status"])
		}
		if agg := aggregateCheckStatus(parsed.Checks); agg != doc["status"] {
			t.Fatalf("aggregateCheckStatus=%q != payload.status=%v", agg, doc["status"])
		}
		// k8s.namespace_usage must be emitted on success (aligning with SKILL.md:36).
		if st, _ := checkStatusByID(t, doc, "k8s.namespace_usage"); st != "pass" {
			t.Fatalf("k8s.namespace_usage = %q, want pass", st)
		}
		// nodes/proxy failure in nodes_readable=True branch must append coverage_gaps[].
		var ctxDoc monitorArtifactContextSnippet
		if err := json.Unmarshal(parsed.JSON, &ctxDoc); err != nil {
			t.Fatalf("unmarshal k8s into monitorArtifactContextSnippet: %v", err)
		}
		hasNodeDiskGap := false
		for _, g := range ctxDoc.CoverageGaps {
			if g.Module == "k8s.node_disk" && strings.Contains(g.Reason, "Forbidden") {
				hasNodeDiskGap = true
			}
		}
		if !hasNodeDiskGap {
			t.Fatalf("expected k8s.node_disk coverage_gap on nodes/proxy failure, got %+v", ctxDoc.CoverageGaps)
		}

		// Subcase 2: collection_errors (pvc read failure) must raise overall to warning (not masked as pass).
		shim2 := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get pvc"*) echo 'Error from server (Forbidden): pvcs is forbidden' >&2; exit 1 ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON)
		dir2 := t.TempDir()
		writeFakeBin(t, dir2, "kubectl", shim2)
		cmd2 := exec.Command("sh", scriptPath)
		cmd2.Env = []string{
			"PATH=" + dir2 + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=c1",
			"DOOPS_TARGET_INSTANCE=k8s-2",
		}
		out2, err := cmd2.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster subcase 2 failed: %v\n%s", err, string(out2))
		}
		parsed2 := extractInspectionArtifact(string(out2), "inspect-k8s-cluster", "inspection")
		var doc2 map[string]any
		if err := json.Unmarshal(parsed2.JSON, &doc2); err != nil {
			t.Fatalf("unmarshal subcase 2 JSON: %v", err)
		}
		if doc2["status"] != "warning" {
			t.Fatalf("collection_errors overall status = %v, want warning", doc2["status"])
		}
		if st, _ := checkStatusByID(t, doc2, "k8s.asset_collection"); st != "warning" {
			t.Fatalf("k8s.asset_collection = %q, want warning", st)
		}

		// Subcase 3: critical k8s.node_disk and critical k8s.clock_sync must both emit signal_class="incident".
		const gib = 1024 * 1024 * 1024
		sumCrit := fmt.Sprintf(`{"node":{"nodeName":"node-1","fs":{"capacityBytes":%d,"availableBytes":%d}}}`, 100*gib, 5*gib)
		leaseNow := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
		leasesJSON := fmt.Sprintf(`{"items":[{"metadata":{"name":"node-1"},"spec":{"renewTime":%q}}]}`, leaseNow)
		shim3 := fmt.Sprintf(`case "$*" in
  *"get nodes"*) printf '%%s\n' '%s' ;;
  *"get leases"*) printf '%%s\n' '%s' ;;
  *"/proxy/stats/summary"*) printf '%%s\n' '%s' ;;
  *"top "*) exit 1 ;;
  *) printf '{"items":[]}\n' ;;
esac`, nodesJSON, leasesJSON, sumCrit)
		dir3 := t.TempDir()
		writeFakeBin(t, dir3, "kubectl", shim3)
		cmd3 := exec.Command("sh", scriptPath)
		cmd3.Env = []string{
			"PATH=" + dir3 + string(os.PathListSeparator) + os.Getenv("PATH"),
			"DOOPS_TARGET_CLUSTER=c1",
			"DOOPS_TARGET_INSTANCE=k8s-3",
			fmt.Sprintf("DOOPS_INPUT_REF_EPOCH_MS=%d", time.Now().UTC().Add(-120*time.Second).UnixMilli()),
		}
		out3, err := cmd3.CombinedOutput()
		if err != nil {
			t.Fatalf("inspect-k8s-cluster subcase 3 failed: %v\n%s", err, string(out3))
		}
		parsed3 := extractInspectionArtifact(string(out3), "inspect-k8s-cluster", "inspection")
		sigs := map[string]string{}
		for _, ck := range parsed3.Checks {
			sigs[ck.ID] = ck.SignalClass
		}
		if sigs["k8s.node_disk"] != "incident" {
			t.Fatalf("critical k8s.node_disk signal_class = %q, want incident", sigs["k8s.node_disk"])
		}
		if sigs["k8s.clock_sync"] != "incident" {
			t.Fatalf("critical k8s.clock_sync signal_class = %q, want incident", sigs["k8s.clock_sync"])
		}
	})
}
