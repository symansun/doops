#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Deploy or upgrade a Kubernetes DoOps Gateway + Web stack purely from CNB
artifacts (CNB container registry + CNB Releases) through an authorized
`doops` target. Zero GitHub URLs or local kubeconfig are used.

Usage:
  bash backend/scripts/deploy-k8s-cnb-gateway.sh \
    [--config-file backend/deploy/instances/<site>.env] \
    --target <doops-target> \
    --domain <doops.example.edu.cn> \
    --tag <vX.Y.Z> \
    --commit <40-hex-commit> \
    [--namespace doops] \
    [--cnb-repo l8ai/ai/doops.sh] \
    [--cnb-registry docker.cnb.cool] \
    [--cnb-web-base https://cnb.cool] \
    [--session <session-id>] \
    [--fresh-download] \
    [--dry-run]

Config file format (plain KEY=VALUE, gitignored under backend/deploy/instances/):
  TARGET=<doops-target>
  NAMESPACE=doops
  DOMAIN=<doops.example.edu.cn>
  CNB_REPO=l8ai/ai/doops.sh
  CNB_REGISTRY=docker.cnb.cool
  CNB_WEB_BASE=https://cnb.cool

Workflow:
  1. Verifies the immutable CNB Web image digest and OCI labels (version/revision)
     on the target via `skopeo inspect`.
  2. Verifies CNB Release `checksums.txt` and `doops-gateway-linux-amd64` SHA-256
     directly from CNB (`https://cnb.cool/<repo>/-/releases/download/<tag>/`).
  3. (--dry-run stops here after inspecting live cluster state.)
  4. Backs up `/var/lib/doops-gateway/gateway.db` (-wal/-shm) inside the PVC.
  5. Runs RES-01 `agent_status` SQLite preflight; if `UPGRADE`, stops writers,
     applies the atomic ALTER migration, and confirms `READY`.
  6. Ensures `Secret/doops-gateway-secret` (`DOOPS_GATEWAY_SECRET_KEY`) exists.
  7. Updates `ConfigMap/doops-gateway-start` (pure CNB download + SHA-256/tag/commit
     verification + PVC binary cache), `Deployment/doops-gateway`, and
     `Deployment/doops-web` with pinned CNB digest and HTTPS console origin.
  8. Waits for rollouts, verifies zero GitHub references in the namespace,
     verifies `doops-gateway version`, Ingress `/`, `/console`, `/health`,
     `/v1/targets` (401), and reports `inventory_machines` count.
EOF
}

DOOPS_BIN="${HOME}/.local/bin/doops"
CONFIG_FILE=""
TARGET=""
NAMESPACE="doops"
DOMAIN=""
TAG=""
COMMIT=""
CNB_REPO="l8ai/ai/doops.sh"
CNB_REGISTRY="docker.cnb.cool"
CNB_WEB_BASE="https://cnb.cool"
SESSION=""
FRESH_DOWNLOAD=false
DRY_RUN=false

# First pass: load --config-file if provided so explicit CLI flags override it.
ARGS=("$@")
for ((i = 0; i < ${#ARGS[@]}; i++)); do
  if [[ "${ARGS[$i]}" == "--config-file" ]]; then
    CONFIG_FILE="${ARGS[$((i + 1))]:-}"
  fi
done

if [[ -n "${CONFIG_FILE}" ]]; then
  if [[ ! -f "${CONFIG_FILE}" ]]; then
    echo "Error: config file not found: ${CONFIG_FILE}" >&2
    exit 2
  fi
  while IFS= read -r raw_line || [[ -n "${raw_line}" ]]; do
    line="${raw_line%%#*}"
    line="$(printf '%s' "${line}" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"
    [[ -z "${line}" ]] && continue
    if [[ ! "${line}" =~ ^([A-Z0-9_]+)=(.*)$ ]]; then
      echo "Error: invalid line in ${CONFIG_FILE}: ${raw_line}" >&2
      exit 2
    fi
    key="${BASH_REMATCH[1]}"
    val="${BASH_REMATCH[2]}"
    val="${val%\"}"
    val="${val#\"}"
    val="${val%\'}"
    val="${val#\'}"
    case "${key}" in
      TARGET) TARGET="${val}" ;;
      NAMESPACE) NAMESPACE="${val}" ;;
      DOMAIN) DOMAIN="${val}" ;;
      CNB_REPO) CNB_REPO="${val}" ;;
      CNB_REGISTRY) CNB_REGISTRY="${val}" ;;
      CNB_WEB_BASE) CNB_WEB_BASE="${val}" ;;
      *) echo "Error: unsupported key '${key}' in ${CONFIG_FILE}" >&2; exit 2 ;;
    esac
  done < "${CONFIG_FILE}"
fi

while [[ $# -gt 0 ]]; do
  case "$1" in
    --config-file) shift 2 ;;
    --target) TARGET="${2:-}"; shift 2 ;;
    --namespace) NAMESPACE="${2:-}"; shift 2 ;;
    --domain) DOMAIN="${2:-}"; shift 2 ;;
    --tag) TAG="${2:-}"; shift 2 ;;
    --commit) COMMIT="${2:-}"; shift 2 ;;
    --cnb-repo) CNB_REPO="${2:-}"; shift 2 ;;
    --cnb-registry) CNB_REGISTRY="${2:-}"; shift 2 ;;
    --cnb-web-base) CNB_WEB_BASE="${2:-}"; shift 2 ;;
    --session) SESSION="${2:-}"; shift 2 ;;
    --fresh-download) FRESH_DOWNLOAD=true; shift ;;
    --dry-run) DRY_RUN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ -z "${TARGET}" || ! "${TARGET}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "Error: --target is required and must be a valid doops target name" >&2
  exit 2
fi
if [[ -z "${NAMESPACE}" || ! "${NAMESPACE}" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]]; then
  echo "Error: --namespace must be a valid Kubernetes namespace" >&2
  exit 2
fi
DOMAIN="${DOMAIN#https://}"
DOMAIN="${DOMAIN#http://}"
DOMAIN="${DOMAIN%/}"
if [[ -z "${DOMAIN}" || ! "${DOMAIN}" =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]]; then
  echo "Error: --domain must be a lowercase hostname without scheme/path (got '${DOMAIN}')" >&2
  exit 2
fi
if [[ ! "${TAG}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "Error: --tag must match vMAJOR.MINOR.PATCH (got '${TAG}')" >&2
  exit 2
fi
if [[ ! "${COMMIT}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "Error: --commit must be a 40-character lowercase commit SHA (got '${COMMIT}')" >&2
  exit 2
fi
CNB_WEB_BASE="${CNB_WEB_BASE%/}"
if [[ "${CNB_REGISTRY}" == *github* || "${CNB_WEB_BASE}" == *github* ]]; then
  echo "Error: CNB-only deployment refuses GitHub registry or release endpoints" >&2
  exit 2
fi
if [[ ! "${CNB_WEB_BASE}" =~ ^https:// ]]; then
  echo "Error: --cnb-web-base must use HTTPS" >&2
  exit 2
fi
if [[ ! -x "${DOOPS_BIN}" ]]; then
  echo "Error: installed doops CLI not found at ${DOOPS_BIN}" >&2
  exit 2
fi

if [[ -z "${SESSION}" ]]; then
  SESSION="deploy-k8s-cnb-${TAG//./-}"
fi

CNB_ASSET_BASE="${CNB_WEB_BASE}/${CNB_REPO}/-/releases/download"
CONSOLE_URL="https://${DOMAIN}"

echo "CNB K8s Gateway + Web deploy plan"
echo "  target:      ${TARGET}"
echo "  namespace:   ${NAMESPACE}"
echo "  domain:      ${CONSOLE_URL}"
echo "  release:     ${TAG} (${COMMIT})"
echo "  CNB image:   ${CNB_REGISTRY}/${CNB_REPO}/web:${TAG}"
echo "  CNB release: ${CNB_ASSET_BASE}/${TAG}/"
echo "  mode:        $(if [[ "${DRY_RUN}" == "true" ]]; then echo dry-run; else echo apply; fi)"

IFS= read -r -d '' REMOTE_SCRIPT <<'REMOTE_EOF' || true
set -euo pipefail

NS="__NS__"
DOMAIN="__DOMAIN__"
CONSOLE_URL="https://${DOMAIN}"
TAG="__TAG__"
COMMIT="__COMMIT__"
CNB_REPO="__CNB_REPO__"
CNB_REGISTRY="__CNB_REGISTRY__"
CNB_ASSET_BASE="__CNB_ASSET_BASE__"
DRY_RUN="__DRY_RUN__"
FRESH_DOWNLOAD="__FRESH_DOWNLOAD__"

echo "=== 1. Verify CNB Web image digest & OCI labels ==="
INSPECT_JSON="$(skopeo inspect "docker://${CNB_REGISTRY}/${CNB_REPO}/web:${TAG}")"
read -r WEB_DIGEST IMG_VER IMG_REV < <(python3 - "${INSPECT_JSON}" <<'PY'
import json, sys
data = json.loads(sys.argv[1])
digest = data.get("Digest", "")
labels = data.get("Labels") or {}
print(digest, labels.get("org.opencontainers.image.version", ""), labels.get("org.opencontainers.image.revision", ""))
PY
)
if [[ ! "${WEB_DIGEST}" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo "Error: failed to resolve immutable CNB web image digest (got '${WEB_DIGEST}')" >&2
  exit 1
fi
if [[ "${IMG_VER}" != "${TAG}" || "${IMG_REV}" != "${COMMIT}" ]]; then
  echo "Error: CNB web image labels mismatch (got version='${IMG_VER}' revision='${IMG_REV}', want '${TAG}' '${COMMIT}')" >&2
  exit 1
fi
WEB_IMAGE="${CNB_REGISTRY}/${CNB_REPO}/web@${WEB_DIGEST}"
echo "Resolved immutable CNB web image: ${WEB_IMAGE}"

echo "=== 2. Verify CNB Release checksums.txt & doops-gateway-linux-amd64 ==="
SUMS_URL="${CNB_ASSET_BASE}/${TAG}/checksums.txt"
BIN_URL="${CNB_ASSET_BASE}/${TAG}/doops-gateway-linux-amd64"
SUMS_TXT="$(curl -fsSL --max-time 20 "${SUMS_URL}")"
GW_SHA="$(printf '%s\n' "${SUMS_TXT}" | awk '$2 == "doops-gateway-linux-amd64" {print $1; exit}')"
if [[ ! "${GW_SHA}" =~ ^[a-f0-9]{64}$ ]]; then
  echo "Error: CNB checksums.txt missing valid sha256 for doops-gateway-linux-amd64 at ${SUMS_URL}" >&2
  exit 1
fi
curl -fsSLI --max-time 20 "${BIN_URL}" >/dev/null
echo "Verified CNB gateway asset: ${BIN_URL} (sha256=${GW_SHA})"

echo "=== 3. Inspect live cluster namespace '${NS}' ==="
kubectl get deploy,pods,svc,ing,pvc -n "${NS}" -o wide

if [[ "${DRY_RUN}" == "true" ]]; then
  if kubectl get deploy,cm,ing -n "${NS}" -o yaml | grep -iq github; then
    echo "Warning: existing manifests in namespace ${NS} still contain github references (apply will remove them)"
  else
    echo "Verified: zero github references in namespace ${NS}"
  fi
  echo "Dry run complete (no cluster mutations performed)."
  exit 0
fi

echo "=== 4. Backup gateway.db inside PVC ==="
TS="$(date -u +%Y%m%dT%H%M%SZ)"
if kubectl get pod -n "${NS}" -l app=doops-gateway --field-selector=status.phase=Running -o name | grep -q .; then
  kubectl exec -n "${NS}" deploy/doops-gateway -- sh -c "
    if [ -f /var/lib/doops-gateway/gateway.db ]; then
      cp -a /var/lib/doops-gateway/gateway.db /var/lib/doops-gateway/gateway.db.bak-${TS}
      [ -f /var/lib/doops-gateway/gateway.db-wal ] && cp -a /var/lib/doops-gateway/gateway.db-wal /var/lib/doops-gateway/gateway.db-wal.bak-${TS} || true
      [ -f /var/lib/doops-gateway/gateway.db-shm ] && cp -a /var/lib/doops-gateway/gateway.db-shm /var/lib/doops-gateway/gateway.db-shm.bak-${TS} || true
      chmod 0600 /var/lib/doops-gateway/gateway.db*.bak-${TS}
      echo 'Backed up gateway.db to gateway.db.bak-${TS}'
    fi
  "
  if [[ "${FRESH_DOWNLOAD}" == "true" ]]; then
    kubectl exec -n "${NS}" deploy/doops-gateway -- rm -rf /var/lib/doops-gateway/bin
    echo "Cleared PVC gateway binary cache for fresh CNB download"
  fi
fi

echo "=== 5. Run RES-01 SQLite preflight (stop writers only if UPGRADE needed) ==="
MIGRATE_STATUS="READY"
if kubectl get pod -n "${NS}" -l app=doops-gateway --field-selector=status.phase=Running -o name | grep -q .; then
  MIGRATE_STATUS="$(kubectl exec -n "${NS}" deploy/doops-gateway -- node -e '
    const fs = require("fs");
    if (!fs.existsSync("/var/lib/doops-gateway/gateway.db")) { console.log("READY"); process.exit(0); }
    const { DatabaseSync } = require("node:sqlite");
    const db = new DatabaseSync("/var/lib/doops-gateway/gateway.db", { readOnly: true });
    const hasTbl = db.prepare("SELECT count(*) c FROM sqlite_master WHERE type='\''table'\'' AND name='\''agent_status'\''").get().c;
    if (!hasTbl) { console.log("READY"); db.close(); process.exit(0); }
    const cols = db.prepare("PRAGMA table_xinfo('\''agent_status'\'')").all().map(r => r.name.toLowerCase());
    db.close();
    console.log(cols.includes("mode") && cols.includes("kubernetes_available") ? "READY" : "UPGRADE");
  ')"
fi
echo "RES-01 preflight status: ${MIGRATE_STATUS}"

if [[ "${MIGRATE_STATUS}" == "UPGRADE" ]]; then
  echo "Stopping doops-gateway writers for RES-01 migration..."
  GW_DEPLOY_JSON="$(kubectl get deployment doops-gateway -n "${NS}" -o json)"
  kubectl scale deployment/doops-gateway -n "${NS}" --replicas=0
  kubectl wait --for=delete pod -l app=doops-gateway -n "${NS}" --timeout=60s || true
  kubectl delete pod doops-gateway-migrate -n "${NS}" --ignore-not-found=true >/dev/null 2>&1 || true
  python3 - "${NS}" "${WEB_IMAGE}" "${GW_DEPLOY_JSON}" <<'PY' | kubectl apply -f -
import json, sys
ns, web_image, raw = sys.argv[1:4]
dep = json.loads(raw)
tpl = dep.get("spec", {}).get("template", {}).get("spec", {})
pod = {
    "apiVersion": "v1",
    "kind": "Pod",
    "metadata": {"name": "doops-gateway-migrate", "namespace": ns},
    "spec": {
        "restartPolicy": "Never",
        "imagePullSecrets": tpl.get("imagePullSecrets", [{"name": "cnb-regcred"}]),
        "nodeSelector": tpl.get("nodeSelector", {"kubernetes.io/arch": "amd64"}),
        "tolerations": tpl.get("tolerations", []),
        "securityContext": tpl.get("securityContext", {"fsGroup": 1000, "runAsGroup": 1000, "runAsUser": 1000}),
        "containers": [{
            "name": "migrate",
            "image": web_image,
            "imagePullPolicy": "IfNotPresent",
            "command": ["node", "-e"],
            "args": [
                'const { DatabaseSync } = require("node:sqlite");'
                'const db = new DatabaseSync("/var/lib/doops-gateway/gateway.db");'
                'const cols = db.prepare("PRAGMA table_xinfo(\'agent_status\')").all().map(r => r.name.toLowerCase());'
                'const stmts = [];'
                'if (!cols.includes("mode")) stmts.push("ALTER TABLE main.agent_status ADD COLUMN mode TEXT NOT NULL DEFAULT \'\';");'
                'if (!cols.includes("kubernetes_available")) stmts.push("ALTER TABLE main.agent_status ADD COLUMN kubernetes_available INTEGER;");'
                'if (stmts.length > 0) db.exec("BEGIN IMMEDIATE; " + stmts.join(" ") + " COMMIT;");'
                'const after = db.prepare("PRAGMA table_xinfo(\'agent_status\')").all().map(r => r.name.toLowerCase());'
                'if (!after.includes("mode") || !after.includes("kubernetes_available")) throw new Error("RES-01 post-check failed");'
                'db.close(); console.log("RES-01 migration READY");'
            ],
            "volumeMounts": [{"mountPath": "/var/lib/doops-gateway", "name": "data"}],
        }],
        "volumes": [{"name": "data", "persistentVolumeClaim": {"claimName": "doops-gateway-data"}}],
    },
}
print(json.dumps(pod))
PY
  kubectl wait --for=jsonpath='{.status.phase}'=Succeeded pod/doops-gateway-migrate -n "${NS}" --timeout=60s
  kubectl logs -n "${NS}" pod/doops-gateway-migrate
  kubectl delete pod doops-gateway-migrate -n "${NS}"
fi

echo "=== 6. Ensure doops-gateway-secret exists ==="
if ! kubectl get secret doops-gateway-secret -n "${NS}" >/dev/null 2>&1; then
  KEY="$(python3 -c 'import secrets; print(secrets.token_hex(32))')"
  kubectl create secret generic doops-gateway-secret -n "${NS}" --from-literal=DOOPS_GATEWAY_SECRET_KEY="${KEY}" >/dev/null
  unset KEY
  echo "Created secret doops-gateway-secret"
else
  echo "Secret doops-gateway-secret already exists"
fi

echo "=== 7. Apply pure-CNB ConfigMap and Deployments ==="
cat <<CMEOF | kubectl apply -f -
apiVersion: v1
kind: ConfigMap
metadata:
  name: doops-gateway-start
  namespace: ${NS}
data:
  start-gateway.js: |
    const crypto = require("crypto");
    const fs = require("fs");
    const path = require("path");
    const https = require("https");
    const {execFileSync, spawn} = require("child_process");
    const tag = process.env.DOOPS_RELEASE_TAG;
    const commit = process.env.DOOPS_SOURCE_COMMIT;
    const expectedSha = (process.env.DOOPS_GATEWAY_SHA256 || "").trim().toLowerCase();
    const assetBase = (process.env.DOOPS_RELEASE_ASSET_BASE || "${CNB_ASSET_BASE}").replace(/\/+$/, "");
    const db = "/var/lib/doops-gateway/gateway.db";
    const cacheDir = "/var/lib/doops-gateway/bin";
    const cachedBin = path.join(cacheDir, "doops-gateway-" + tag);
    const bin = "/tmp/doops-gateway";
    const marker = "/var/lib/doops-gateway/initial-admin.txt";
    function verifyBuffer(buf, sha) {
      if (sha) {
        const actual = crypto.createHash("sha256").update(buf).digest("hex");
        if (actual !== sha) throw new Error("checksum mismatch: expected " + sha + ", got " + actual);
      }
      if (!buf.includes(Buffer.from(tag)) || !buf.includes(Buffer.from(commit))) {
        throw new Error("release identity missing");
      }
    }
    function get(url, depth = 0) {
      if (depth > 8) return Promise.reject(new Error("too many redirects: " + url));
      return new Promise((resolve, reject) => {
        https.get(url, {headers: {"User-Agent": "doops-gateway-bootstrap"}}, (res) => {
          if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
            res.resume();
            const next = new URL(res.headers.location, url).toString();
            get(next, depth + 1).then(resolve, reject);
            return;
          }
          if (res.statusCode !== 200) {
            reject(new Error(url + " " + res.statusCode));
            res.resume();
            return;
          }
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => resolve(Buffer.concat(chunks)));
        }).on("error", reject);
      });
    }
    (async () => {
      let binary = null;
      if (fs.existsSync(cachedBin)) {
        try {
          const buf = fs.readFileSync(cachedBin);
          verifyBuffer(buf, expectedSha);
          binary = buf;
          console.log("[bootstrap] using verified cached gateway binary:", cachedBin);
        } catch (err) {
          console.warn("[bootstrap] cached binary invalid, will redownload:", err.message);
        }
      }
      if (!binary) {
        const base = assetBase + "/" + tag;
        console.log("[bootstrap] downloading gateway binary from CNB:", base);
        const sums = (await get(base + "/checksums.txt")).toString("utf8");
        const asset = "doops-gateway-linux-amd64";
        const expected = sums.split("\n").map((line) => line.trim().split(/\s+/)).find((parts) => parts[1] === asset);
        if (!expected) throw new Error("checksum entry missing");
        const targetSha = expectedSha || expected[0];
        if (expectedSha && expected[0] !== expectedSha) {
          throw new Error("checksums.txt mismatch with DOOPS_GATEWAY_SHA256");
        }
        binary = await get(base + "/" + asset);
        verifyBuffer(binary, targetSha);
        fs.mkdirSync(cacheDir, {recursive: true});
        fs.writeFileSync(cachedBin + ".tmp", binary, {mode: 0o755});
        fs.renameSync(cachedBin + ".tmp", cachedBin);
        console.log("[bootstrap] verified and cached CNB gateway binary:", cachedBin);
      }
      fs.writeFileSync(bin, binary, {mode: 0o755});
      if (!fs.existsSync(marker)) {
        const password = crypto.randomBytes(18).toString("base64url");
        execFileSync(bin, ["user", "create", "-name", "admin", "-password-stdin", "-db", db], {input: password + "\n", stdio: ["pipe", "inherit", "inherit"]});
        execFileSync(bin, ["grant", "-user", "admin", "-admin", "-db", db], {stdio: "inherit"});
        fs.writeFileSync(marker, "user=admin\n", {mode: 0o600});
      }
      const child = spawn(bin, ["serve", "-db", db, "-port", "42222"], {stdio: "inherit"});
      process.on("SIGTERM", () => child.kill("SIGTERM"));
      process.on("SIGINT", () => child.kill("SIGINT"));
      child.on("exit", (code) => process.exit(code == null ? 1 : code));
    })().catch((err) => {
      console.error(err);
      process.exit(1);
    });
CMEOF

kubectl patch deployment doops-gateway -n "${NS}" --type=strategic -p "{
  \"spec\": {
    \"replicas\": 1,
    \"template\": {
      \"metadata\": {
        \"labels\": {
          \"app.kubernetes.io/version\": \"${TAG}\"
        }
      },
      \"spec\": {
        \"containers\": [{
          \"name\": \"gateway\",
          \"image\": \"${WEB_IMAGE}\",
          \"env\": [
            {\"name\": \"DOOPS_RELEASE_TAG\", \"value\": \"${TAG}\"},
            {\"name\": \"DOOPS_SOURCE_COMMIT\", \"value\": \"${COMMIT}\"},
            {\"name\": \"DOOPS_GATEWAY_SHA256\", \"value\": \"${GW_SHA}\"},
            {\"name\": \"DOOPS_RELEASE_ASSET_BASE\", \"value\": \"${CNB_ASSET_BASE}\"},
            {\"name\": \"DOOPS_GATEWAY_SECRET_KEY\", \"valueFrom\": {\"secretKeyRef\": {\"name\": \"doops-gateway-secret\", \"key\": \"DOOPS_GATEWAY_SECRET_KEY\"}}}
          ]
        }]
      }
    }
  }
}"

kubectl patch deployment doops-web -n "${NS}" --type=strategic -p "{
  \"spec\": {
    \"template\": {
      \"metadata\": {
        \"labels\": {
          \"app.kubernetes.io/version\": \"${TAG}\"
        }
      },
      \"spec\": {
        \"containers\": [{
          \"name\": \"web\",
          \"image\": \"${WEB_IMAGE}\",
          \"env\": [
            {\"name\": \"DOOPS_CONSOLE_ALLOWED_GATEWAYS\", \"value\": \"${CONSOLE_URL}\"},
            {\"name\": \"DOOPS_CONSOLE_ORIGIN\", \"value\": \"${CONSOLE_URL}\"}
          ]
        }]
      }
    }
  }
}"

echo "=== 8. Wait for rollouts & verify ==="
kubectl rollout status deployment/doops-gateway -n "${NS}" --timeout=180s
kubectl rollout status deployment/doops-web -n "${NS}" --timeout=180s

if kubectl get deploy,cm,ing -n "${NS}" -o yaml | grep -iq github; then
  echo "Error: found unexpected github reference in namespace ${NS}" >&2
  exit 1
fi
echo "Verified: zero github references in namespace ${NS}"

ACTUAL_VER="$(kubectl exec -n "${NS}" deploy/doops-gateway -- /tmp/doops-gateway version)"
EXPECTED_VER="release=${TAG} commit=${COMMIT}"
if [[ "${ACTUAL_VER}" != "${EXPECTED_VER}" ]]; then
  echo "Error: running gateway version '${ACTUAL_VER}' != '${EXPECTED_VER}'" >&2
  exit 1
fi
echo "Verified gateway version: ${ACTUAL_VER}"

for _ in $(seq 1 15); do
  code="$(curl -sk -o /dev/null -w '%{http_code}' "${CONSOLE_URL}/health" || true)"
  [[ "${code}" == "200" ]] && break
  sleep 2
done
test "$(curl -sk -o /dev/null -w '%{http_code}' "${CONSOLE_URL}/")" = "200"
test "$(curl -sk -o /dev/null -w '%{http_code}' "${CONSOLE_URL}/console")" = "200"
test "$(curl -sk "${CONSOLE_URL}/health")" = "ok"
test "$(curl -sk -o /dev/null -w '%{http_code}' "${CONSOLE_URL}/v1/targets")" = "401"
echo "Verified Ingress endpoints: / (200), /console (200), /health (200 ok), /v1/targets unauth (401)"

kubectl exec -n "${NS}" deploy/doops-gateway -- node -e '
  const { DatabaseSync } = require("node:sqlite");
  const db = new DatabaseSync("/var/lib/doops-gateway/gateway.db", { readOnly: true });
  console.log("Verified inventory_machines count:", db.prepare("SELECT count(*) c FROM inventory_machines").get().c);
  db.close();
'
kubectl get pods -n "${NS}" -o wide
REMOTE_EOF

REMOTE_SCRIPT="${REMOTE_SCRIPT//__NS__/${NAMESPACE}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__DOMAIN__/${DOMAIN}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__TAG__/${TAG}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__COMMIT__/${COMMIT}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__CNB_REPO__/${CNB_REPO}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__CNB_REGISTRY__/${CNB_REGISTRY}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__CNB_ASSET_BASE__/${CNB_ASSET_BASE}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__DRY_RUN__/${DRY_RUN}}"
REMOTE_SCRIPT="${REMOTE_SCRIPT//__FRESH_DOWNLOAD__/${FRESH_DOWNLOAD}}"

"${DOOPS_BIN}" -session "${SESSION}" exec --raw --target "${TARGET}" --cmd "${REMOTE_SCRIPT}"
