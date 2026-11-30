#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Build (or take prebuilt) doops-gateway-linux-amd64 + checksums.txt and publish
them to a CNB Release for K8s / CNB-only deployments.

Usage:
  bash backend/scripts/publish-cnb-gateway-release.sh \
    --tag vX.Y.Z \
    --commit <40-hex-commit> \
    [--repo <org/repo>] \
    [--assets-dir <dir>] \
    [--cnb-api-base <https://api.cnb.cool>] \
    [--cnb-web-base <https://cnb.cool>] \
    [--make-latest true|false|legacy] \
    [--dry-run]

Modes:
  Default (no --assets-dir):
    Builds linux/amd64 doops-gateway via backend/scripts/build-gateway.sh,
    verifies its embedded release/commit identity, generates checksums.txt,
    and uploads both files to the CNB Release.
  --assets-dir DIR:
    Verifies existing checksums.txt + doops-gateway-linux-amd64 in DIR and
    uploads them to the CNB Release without rebuilding.

Authentication:
  - In CNB CI: uses CNB_TOKEN against CNB_API_ENDPOINT (default https://api.cnb.cool).
  - Locally: falls back to authenticated `cnb` CLI if CNB_TOKEN is unset.
EOF
}

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

TAG="${CNB_BRANCH:-}"
COMMIT="${CNB_COMMIT:-}"
CNB_REPO="${CNB_REPO_SLUG:-l8ai/ai/doops.sh}"
CNB_API_BASE="${CNB_API_ENDPOINT:-https://api.cnb.cool}"
CNB_WEB_BASE="https://cnb.cool"
ASSETS_DIR=""
MAKE_LATEST="true"
DRY_RUN=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tag) TAG="${2:-}"; shift 2 ;;
    --commit) COMMIT="${2:-}"; shift 2 ;;
    --repo) CNB_REPO="${2:-}"; shift 2 ;;
    --assets-dir) ASSETS_DIR="${2:-}"; shift 2 ;;
    --cnb-api-base) CNB_API_BASE="${2:-}"; shift 2 ;;
    --cnb-web-base) CNB_WEB_BASE="${2:-}"; shift 2 ;;
    --make-latest) MAKE_LATEST="${2:-}"; shift 2 ;;
    --dry-run) DRY_RUN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ ! "${TAG}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "Error: --tag must match vMAJOR.MINOR.PATCH (got '${TAG}')" >&2
  exit 2
fi
if [[ ! "${COMMIT}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "Error: --commit must be a 40-character lowercase commit SHA (got '${COMMIT}')" >&2
  exit 2
fi
if [[ -z "${CNB_REPO}" || "${CNB_REPO}" != */* ]]; then
  echo "Error: --repo must be a CNB repository slug like org/repo (got '${CNB_REPO}')" >&2
  exit 2
fi
case "${MAKE_LATEST}" in
  true|false|legacy) ;;
  *) echo "Error: --make-latest must be true, false, or legacy" >&2; exit 2 ;;
esac

CNB_API_BASE="${CNB_API_BASE%/}"
CNB_WEB_BASE="${CNB_WEB_BASE%/}"

TMP_DIR=""
cleanup() {
  if [[ -n "${TMP_DIR}" && -d "${TMP_DIR}" ]]; then
    rm -rf "${TMP_DIR}"
  fi
}
trap cleanup EXIT

if [[ -n "${ASSETS_DIR}" ]]; then
  WORK_DIR="${ASSETS_DIR}"
  if [[ ! -f "${WORK_DIR}/checksums.txt" || ! -f "${WORK_DIR}/doops-gateway-linux-amd64" ]]; then
    echo "Error: --assets-dir must contain checksums.txt and doops-gateway-linux-amd64" >&2
    exit 2
  fi
else
  TMP_DIR="$(mktemp -d)"
  WORK_DIR="${TMP_DIR}"
  echo "Building doops-gateway-linux-amd64 (${TAG}, ${COMMIT})..."
  (
    cd "${REPO_ROOT}/backend/gateway"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
      go build -buildvcs=false -trimpath \
        -ldflags="-X github.com/user/doops/agent/pkg/release.Version=${TAG} -X github.com/user/doops/agent/pkg/release.Commit=${COMMIT}" \
        -o "${WORK_DIR}/doops-gateway-linux-amd64" .
  )
  chmod 0755 "${WORK_DIR}/doops-gateway-linux-amd64"
  (
    cd "${WORK_DIR}"
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum doops-gateway-linux-amd64 > checksums.txt
    else
      shasum -a 256 doops-gateway-linux-amd64 > checksums.txt
    fi
  )
fi

echo "Verifying checksum and embedded release identity..."
python3 - "${WORK_DIR}" "${TAG}" "${COMMIT}" <<'PY'
import hashlib, os, sys

work_dir, tag, commit = sys.argv[1], sys.argv[2], sys.argv[3]
sums_path = os.path.join(work_dir, "checksums.txt")
bin_path = os.path.join(work_dir, "doops-gateway-linux-amd64")

expected = None
with open(sums_path, "r", encoding="utf-8") as f:
    for line in f:
        parts = line.strip().split()
        if len(parts) == 2 and parts[1] == "doops-gateway-linux-amd64":
            expected = parts[0].lower()
            break
if not expected:
    raise SystemExit("checksums.txt missing entry for doops-gateway-linux-amd64")

data = open(bin_path, "rb").read()
actual = hashlib.sha256(data).hexdigest()
if actual != expected:
    raise SystemExit(f"checksum mismatch: expected {expected}, got {actual}")
if tag.encode("utf-8") not in data or commit.encode("utf-8") not in data:
    raise SystemExit(f"binary missing embedded release identity ({tag} / {commit})")
print(f"Verified doops-gateway-linux-amd64: sha256={actual} size={len(data)}")
PY

if [[ "$(uname -s)" == "Linux" && "$(uname -m)" == "x86_64" ]]; then
  actual_ver="$("${WORK_DIR}/doops-gateway-linux-amd64" version)"
  expected_ver="release=${TAG} commit=${COMMIT}"
  if [[ "${actual_ver}" != "${expected_ver}" ]]; then
    echo "Error: binary version '${actual_ver}' != expected '${expected_ver}'" >&2
    exit 1
  fi
fi

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "Dry run complete: would publish ${TAG} (${COMMIT}) to ${CNB_WEB_BASE}/${CNB_REPO}/-/releases/download/${TAG}/"
  exit 0
fi

python3 - "${WORK_DIR}" "${CNB_REPO}" "${TAG}" "${COMMIT}" "${CNB_API_BASE}" "${CNB_WEB_BASE}" "${MAKE_LATEST}" <<'PY'
import json, os, re, shutil, subprocess, sys, urllib.error, urllib.parse, urllib.request

work_dir, repo, tag, commit, api_base, web_base, make_latest = sys.argv[1:8]
cnb_token = os.environ.get("CNB_TOKEN", "").strip()
use_cli = not bool(cnb_token)

if use_cli and not shutil.which("cnb"):
    raise SystemExit("Error: neither CNB_TOKEN nor `cnb` CLI is available")

def api_req(method, path, payload=None):
    url = f"{api_base}{path}"
    data = json.dumps(payload).encode("utf-8") if payload is not None else None
    headers = {
        "Authorization": f"Bearer {cnb_token}",
        "Accept": "application/json",
    }
    if data is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read().decode("utf-8", "replace")
            return resp.status, (json.loads(raw) if raw.strip() else {})
    except urllib.error.HTTPError as e:
        raw = e.read().decode("utf-8", "replace")
        return e.code, raw

def cnb_cli(args):
    p = subprocess.run(["cnb", *args], text=True, capture_output=True)
    return p.returncode, p.stdout, p.stderr

def get_or_create_release():
    if not use_cli:
        code, body = api_req("GET", f"/{repo}/-/releases/tags/{urllib.parse.quote(tag, safe='')}")
        if code == 200 and isinstance(body, dict) and body.get("id"):
            print(f"Found existing CNB release {tag} (id={body['id']})")
            return str(body["id"])
        code, body = api_req("POST", f"/{repo}/-/releases", {
            "tag_name": tag,
            "target_commitish": commit,
            "name": tag,
            "body": f"Release {tag} (commit {commit})",
            "make_latest": make_latest,
        })
        if code not in (200, 201) or not isinstance(body, dict) or not body.get("id"):
            raise SystemExit(f"Failed to create CNB release {tag}: HTTP {code} {body}")
        print(f"Created CNB release {tag} (id={body['id']})")
        return str(body["id"])

    rc, out, err = cnb_cli(["releases", "get-release-by-tag", "--repo", repo, "--tag", tag])
    if rc == 0:
        m = re.search(r'^\s*id:\s*"?([^"\s]+)"?', out, re.M)
        if m:
            print(f"Found existing CNB release {tag} (id={m.group(1)})")
            return m.group(1)
    rc, out, err = cnb_cli([
        "releases", "post-release",
        "--repo", repo,
        "--tag-name", tag,
        "--target-commitish", commit,
        "--name", tag,
        "--body", f"Release {tag} (commit {commit})",
        "--make-latest", make_latest,
    ])
    if rc != 0:
        raise SystemExit(f"cnb post-release failed ({rc}): {out}\n{err}")
    rc, out, err = cnb_cli(["releases", "get-release-by-tag", "--repo", repo, "--tag", tag])
    m = re.search(r'^\s*id:\s*"?([^"\s]+)"?', out, re.M)
    if rc != 0 or not m:
        raise SystemExit(f"Failed to read created CNB release {tag}: {out}\n{err}")
    print(f"Created CNB release {tag} (id={m.group(1)})")
    return m.group(1)

def request_upload(release_id, name, size):
    if not use_cli:
        code, body = api_req("POST", f"/{repo}/-/releases/{release_id}/asset-upload-url", {
            "asset_name": name,
            "size": size,
            "overwrite": True,
        })
        if code not in (200, 201) or not isinstance(body, dict):
            raise SystemExit(f"Failed to request upload URL for {name}: HTTP {code} {body}")
        return body.get("upload_url", ""), body.get("verify_url", "")
    rc, out, err = cnb_cli([
        "releases", "post-release-asset-upload-url",
        "--repo", repo,
        "--release-id", release_id,
        "--asset-name", name,
        "--size", str(size),
        "--overwrite",
    ])
    if rc != 0:
        raise SystemExit(f"upload-url failed for {name}: {out}\n{err}")
    m_up = re.search(r'^\s*upload_url:\s*"?([^"\s]+)"?', out, re.M)
    m_ver = re.search(r'^\s*verify_url:\s*"?([^"\s]+)"?', out, re.M)
    return (m_up.group(1) if m_up else ""), (m_ver.group(1) if m_ver else "")

def confirm_upload(release_id, verify_url):
    parsed = urllib.parse.urlparse(verify_url)
    qs = urllib.parse.parse_qs(parsed.query)
    upload_token = (qs.get("token") or qs.get("upload_token") or [""])[0]
    asset_path = (qs.get("asset_path") or [""])[0]
    if not upload_token or not asset_path:
        m = re.search(r"asset-upload-confirmation/([^/]+)/(.*)$", parsed.path)
        if m:
            upload_token = upload_token or m.group(1)
            asset_path = asset_path or m.group(2)
    if not upload_token or not asset_path:
        raise SystemExit(f"Could not parse confirmation token/path from verify_url: {parsed.path}")
    if not use_cli:
        confirm_path = f"/{repo}/-/releases/{release_id}/asset-upload-confirmation/{urllib.parse.quote(upload_token, safe='')}/{asset_path}?ttl=0"
        code, body = api_req("POST", confirm_path)
        if code not in (200, 201, 204):
            raise SystemExit(f"Upload confirmation failed: HTTP {code} {body}")
        return
    rc, out, err = cnb_cli([
        "releases", "post-release-asset-upload-confirmation",
        "--repo", repo,
        "--release-id", release_id,
        "--upload-token", upload_token,
        "--asset-path", asset_path,
        "--ttl", "0",
    ])
    if rc != 0:
        raise SystemExit(f"Upload confirmation failed: {out}\n{err}")

release_id = get_or_create_release()
for fname in ("checksums.txt", "doops-gateway-linux-amd64"):
    fpath = os.path.join(work_dir, fname)
    fsize = os.path.getsize(fpath)
    print(f"Uploading {fname} ({fsize} bytes) to CNB release {tag}...")
    upload_url, verify_url = request_upload(release_id, fname, fsize)
    if not upload_url or not verify_url:
        raise SystemExit(f"Missing upload_url/verify_url for {fname}")
    subprocess.run(
        ["curl", "-fsS", "-X", "PUT", "-T", fpath, "-H", "Content-Type: application/octet-stream", upload_url],
        check=True,
    )
    confirm_upload(release_id, verify_url)
    print(f"Published {web_base}/{repo}/-/releases/download/{tag}/{fname}")

# Post-publish verification directly against CNB download URLs
sums_url = f"{web_base}/{repo}/-/releases/download/{tag}/checksums.txt"
bin_url = f"{web_base}/{repo}/-/releases/download/{tag}/doops-gateway-linux-amd64"
p_sums = subprocess.run(["curl", "-fsSL", "--max-time", "20", sums_url], text=True, capture_output=True, check=True)
if "doops-gateway-linux-amd64" not in p_sums.stdout:
    raise SystemExit(f"Post-publish checksums.txt missing doops-gateway-linux-amd64: {sums_url}")
p_head = subprocess.run(["curl", "-fsSLI", "--max-time", "20", bin_url], text=True, capture_output=True, check=True)
expected_size = str(os.path.getsize(os.path.join(work_dir, "doops-gateway-linux-amd64")))
if f"content-length: {expected_size}" not in p_head.stdout.lower():
    raise SystemExit(f"Post-publish HEAD size check failed for {bin_url}")
print(f"Verified CNB release assets live at {web_base}/{repo}/-/releases/download/{tag}/")
PY
