#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Deploy the Next.js DoOps console to the audited Gateway host boundary.

Usage:
  bash backend/scripts/deploy-web-console.sh \
    --host <gateway-ssh-host> \
    --image registry.example.com/doops-agent/web@sha256:<digest>

Options:
  --host HOST         Gateway SSH host or IP. Required.
  --user USER         SSH user. Default: ubuntu.
  --port PORT         SSH port. Default: 22.
  --image IMAGE       Immutable Web image digest. Required.
  --gateway URL       Allowed Gateway origin. Default: https://doops.l8ai.cn.
  --console-origin URL Public HTTPS console origin for TLS-terminating proxies.
  --show-github-links BOOL Toggle GitHub links on portal/docs (true|false). Default: true.
  --trusted-proxy-hops N   Override DOOPS_CONSOLE_TRUSTED_PROXY_HOPS (0..16); omitted preserves existing container env.
  --dry-run           Verify host, Docker, current container, and image only.
EOF
}

HOST=""
SSH_USER="ubuntu"
SSH_PORT="22"
IMAGE=""
GATEWAY="https://doops.l8ai.cn"
CONSOLE_ORIGIN=""
SHOW_GITHUB_LINKS="true"
TRUSTED_PROXY_HOPS=""
DRY_RUN=false

while [[ $# -gt 0 ]]; do
  case "$1" in
    --host) HOST="${2:-}"; shift 2 ;;
    --user) SSH_USER="${2:-}"; shift 2 ;;
    --port) SSH_PORT="${2:-}"; shift 2 ;;
    --image) IMAGE="${2:-}"; shift 2 ;;
    --gateway) GATEWAY="${2:-}"; shift 2 ;;
    --console-origin) CONSOLE_ORIGIN="${2:?--console-origin requires a URL}"; shift 2 ;;
    --show-github-links) SHOW_GITHUB_LINKS="${2:?--show-github-links requires true or false}"; shift 2 ;;
    --trusted-proxy-hops) TRUSTED_PROXY_HOPS="${2:?--trusted-proxy-hops requires 0..16}"; shift 2 ;;
    --dry-run) DRY_RUN=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ -z "${HOST}" || "${HOST}" == *[/:,]* ]]; then
  echo "--host must be a real SSH host or IP" >&2
  exit 2
fi
if [[ ! "${IMAGE}" =~ @sha256:[a-f0-9]{64}$ ]]; then
  echo "--image must use an immutable sha256 registry digest" >&2
  exit 2
fi
if [[ ! "${GATEWAY}" =~ ^https://[^/?#]+$ ]]; then
  echo "--gateway must be an HTTPS origin without a path" >&2
  exit 2
fi

if [[ -n "$CONSOLE_ORIGIN" ]]; then
  if [[ ! "$CONSOLE_ORIGIN" =~ ^https://[a-z0-9.-]+(:[1-9][0-9]{0,4})?$ ]] ||
     [[ "$CONSOLE_ORIGIN" =~ :([0-9]+)$ && "${BASH_REMATCH[1]}" -gt 65535 ]]; then
    echo "--console-origin must be a lowercase HTTPS origin without a path" >&2
    exit 2
  fi
  CONSOLE_ORIGIN="${CONSOLE_ORIGIN%:443}"
fi

if [[ "${SHOW_GITHUB_LINKS}" != "true" && "${SHOW_GITHUB_LINKS}" != "false" ]]; then
  echo "--show-github-links must be true or false" >&2
  exit 2
fi
if [[ -n "${TRUSTED_PROXY_HOPS}" ]] && [[ ! "${TRUSTED_PROXY_HOPS}" =~ ^([0-9]|1[0-6])$ ]]; then
  echo "--trusted-proxy-hops must be an integer from 0 to 16" >&2
  exit 2
fi

deploy_id="$(date -u +%Y%m%dT%H%M%SZ)-$$"
candidate="doops-web-candidate-${deploy_id}"
backup="doops-web-rollback-${deploy_id}"
SSH=(ssh -o BatchMode=yes -p "${SSH_PORT}" "${SSH_USER}@${HOST}")

echo "Web console deploy plan"
echo "  host: ${SSH_USER}@${HOST}:${SSH_PORT}"
echo "  image: ${IMAGE}"
echo "  allowed Gateway: ${GATEWAY}"
echo "  console origin: ${CONSOLE_ORIGIN:-derive from request}"
echo "  show GitHub links: ${SHOW_GITHUB_LINKS}"

"${SSH[@]}" "set -e
hostname
sudo -n docker inspect doops-web >/dev/null
sudo -n docker pull --platform linux/amd64 '${IMAGE}' >/dev/null
sudo -n docker image inspect '${IMAGE}' >/dev/null
"

if [[ "${DRY_RUN}" == "true" ]]; then
  echo "Dry run complete."
  exit 0
fi

"${SSH[@]}" bash -s -- "${IMAGE}" "${GATEWAY}" "${candidate}" "${backup}" "${CONSOLE_ORIGIN}" "${SHOW_GITHUB_LINKS}" "${TRUSTED_PROXY_HOPS}" <<'REMOTE'
set -euo pipefail
image="$1"
gateway="$2"
candidate="$3"
backup="$4"
console_origin="${5:-}"
show_github_links="${6:-true}"
trusted_proxy_hops="${7:-}"
committed=false

# Preserve DOOPS_CONSOLE_FORWARD_SECRET (and DOOPS_CONSOLE_TRUSTED_PROXY_HOPS when
# not overridden) from the existing doops-web container without printing secrets.
env_file="$(mktemp)"
chmod 600 "$env_file"
existing_env="$(sudo -n docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' doops-web 2>/dev/null || true)"
{
  printf 'DOOPS_CONSOLE_ALLOWED_GATEWAYS=%s\n' "$gateway"
  printf 'DOOPS_CONSOLE_ORIGIN=%s\n' "$console_origin"
  printf 'DOOPS_SHOW_GITHUB_LINKS=%s\n' "$show_github_links"
  fwd_secret="$(printf '%s\n' "$existing_env" | awk -F= '$1=="DOOPS_CONSOLE_FORWARD_SECRET"{print substr($0,index($0,"=")+1); exit}')"
  if [[ -n "$fwd_secret" ]]; then
    printf 'DOOPS_CONSOLE_FORWARD_SECRET=%s\n' "$fwd_secret"
  fi
  if [[ -n "$trusted_proxy_hops" ]]; then
    printf 'DOOPS_CONSOLE_TRUSTED_PROXY_HOPS=%s\n' "$trusted_proxy_hops"
  else
    prev_hops="$(printf '%s\n' "$existing_env" | awk -F= '$1=="DOOPS_CONSOLE_TRUSTED_PROXY_HOPS"{print substr($0,index($0,"=")+1); exit}')"
    if [[ -n "$prev_hops" ]]; then
      printf 'DOOPS_CONSOLE_TRUSTED_PROXY_HOPS=%s\n' "$prev_hops"
    fi
  fi
} > "$env_file"

cleanup() {
  rm -f "$env_file"
  sudo -n docker rm -f "$candidate" >/dev/null 2>&1 || true
  if [[ "$committed" != "true" ]] && sudo -n docker inspect "$backup" >/dev/null 2>&1; then
    sudo -n docker rm -f doops-web >/dev/null 2>&1 || true
    sudo -n docker rename "$backup" doops-web
    sudo -n docker start doops-web >/dev/null
  fi
}
trap cleanup EXIT

check_console_origin() {
  local port="$1"
  [[ -n "$console_origin" ]] || return 0
  test "$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/login" \
    -H "Origin: $console_origin" -H "Content-Type: application/json" --data '{}' || true)" = "400"
  test "$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/login" \
    -H "Origin: http://cross-origin.invalid" -H "Content-Type: application/json" --data '{}' || true)" = "403"
}

sudo -n docker run -d --name "$candidate" \
  --env-file "$env_file" \
  -p 127.0.0.1:3001:3000 \
  "$image" >/dev/null
for _ in $(seq 1 30); do
  code="$(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3001/ || true)"
  [[ "$code" == "200" ]] && break
  sleep 1
done
test "$(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3001/)" = "200"
check_console_origin 3001
sudo -n docker rm -f "$candidate" >/dev/null

sudo -n docker stop doops-web >/dev/null
sudo -n docker rename doops-web "$backup"
sudo -n docker run -d --name doops-web --restart unless-stopped \
  --env-file "$env_file" \
  -p 127.0.0.1:3000:3000 \
  "$image" >/dev/null
for _ in $(seq 1 30); do
  code="$(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3000/ || true)"
  [[ "$code" == "200" ]] && break
  sleep 1
done
test "$(curl -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:3000/)" = "200"
check_console_origin 3000
test "$(sudo -n docker inspect --format '{{.Config.Image}}' doops-web)" = "$image"
test "$(sudo -n docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' doops-web |
  awk -F= '$1 == "DOOPS_CONSOLE_ALLOWED_GATEWAYS" {print $2}')" = "$gateway"

committed=true
trap - EXIT
echo "Web console deployed; rollback container=$backup"
REMOTE
