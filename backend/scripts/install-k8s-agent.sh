#!/usr/bin/env bash
# Standard one-command Kubernetes installer for doops-agent using the official
# Helm chart (backend/deploy/helm/doops-agent).
#
# By default, installs the latest v0.3.* Helm chart and tracks image tag `latest`
# with pullPolicy=Always so Pods rescheduled after registry retention prunes old
# version tags do not get stuck in ImagePullBackOff. Pass --digest explicitly
# when immutable pinning is required (e.g. air-gapped mirrors or controlled rollouts).
#
# Usage (open registration Gateway, no token required):
#   bash backend/scripts/install-k8s-agent.sh \
#     --gateway https://doops.example.com \
#     --cluster my-cluster --instance my-instance
#
# Optional flags:
#   --namespace <ns>            Target namespace (default: doops-system)
#   --release <name>            Helm release & workload name (default: doops-agent)
#   --version <tag>             Helm chart git tag (default: latest v0.3.* tag on --repo-url)
#   --repository <repo>         Container repository (default: docker.cnb.cool/l8ai/ai/doops.sh)
#   --image-tag <tag>           Container image tag (default: latest)
#   --digest <sha256:...>       Optional immutable image digest (switches pullPolicy to IfNotPresent)
#   --image-pull-secret <name>  Existing imagePullSecret name in target namespace
#   --enroll-token-file <path>  File containing enrollment token (only needed for locked/strict Gateways)
#   --cleanup-legacy            Remove non-Helm deployment, old entrypoint CM, stuck Terminating pods
#                               owned by this release, and unmanaged SA/CRB before installing
#   --no-privileged             Disable hostAccess and privileged mode (defaults clusterRole to edit)
#   --cluster-role <name>       RBAC role to bind (default: cluster-admin, or edit with --no-privileged)
#   --rbac-namespaces <ns,...>  Comma-separated namespaces when using --no-privileged
#   --chart-dir <path>          Use a local doops-agent Helm chart directory instead of cloning
#   --repo-url <url>            Git URL to fetch the Helm chart from (default: https://cnb.cool/l8ai/ai/doops.sh.git)
#   --dry-run                   Render and validate Helm manifests without modifying the cluster
set -euo pipefail

DEFAULT_REPOSITORY="docker.cnb.cool/l8ai/ai/doops.sh"
DEFAULT_REPO_URL="https://cnb.cool/l8ai/ai/doops.sh.git"

GATEWAY_URL=""
CLUSTER=""
INSTANCE=""
NAMESPACE="doops-system"
RELEASE="doops-agent"
VERSION=""
REPOSITORY="$DEFAULT_REPOSITORY"
IMAGE_TAG="latest"
DIGEST=""
IMAGE_PULL_SECRET=""
ENROLL_TOKEN_FILE=""
CLEANUP_LEGACY=0
PRIVILEGED=1
CLUSTER_ROLE=""
RBAC_NAMESPACES=""
CHART_DIR=""
REPO_URL="$DEFAULT_REPO_URL"
DRY_RUN=0

usage() {
  sed -n '2,31p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --gateway) GATEWAY_URL="${2:-}"; shift 2 ;;
    --cluster) CLUSTER="${2:-}"; shift 2 ;;
    --instance) INSTANCE="${2:-}"; shift 2 ;;
    --namespace) NAMESPACE="${2:-}"; shift 2 ;;
    --release) RELEASE="${2:-}"; shift 2 ;;
    --version) VERSION="${2:-}"; shift 2 ;;
    --repository) REPOSITORY="${2:-}"; shift 2 ;;
    --image-tag) IMAGE_TAG="${2:-}"; shift 2 ;;
    --digest) DIGEST="${2:-}"; shift 2 ;;
    --image-pull-secret) IMAGE_PULL_SECRET="${2:-}"; shift 2 ;;
    --enroll-token-file) ENROLL_TOKEN_FILE="${2:-}"; shift 2 ;;
    --cleanup-legacy) CLEANUP_LEGACY=1; shift ;;
    --no-privileged) PRIVILEGED=0; shift ;;
    --cluster-role) CLUSTER_ROLE="${2:-}"; shift 2 ;;
    --rbac-namespaces) RBAC_NAMESPACES="${2:-}"; shift 2 ;;
    --chart-dir) CHART_DIR="${2:-}"; shift 2 ;;
    --repo-url) REPO_URL="${2:-}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

[[ -n "$GATEWAY_URL" ]] || { echo "--gateway is required" >&2; exit 2; }
[[ -n "$CLUSTER" ]] || { echo "--cluster is required" >&2; exit 2; }
[[ -n "$INSTANCE" ]] || { echo "--instance is required" >&2; exit 2; }
[[ "$GATEWAY_URL" =~ ^https?:// ]] || { echo "--gateway must start with http:// or https://" >&2; exit 2; }
[[ "$CLUSTER" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "invalid --cluster: $CLUSTER" >&2; exit 2; }
[[ "$INSTANCE" =~ ^[A-Za-z0-9._-]+$ ]] || { echo "invalid --instance: $INSTANCE" >&2; exit 2; }
[[ "$NAMESPACE" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "invalid --namespace: $NAMESPACE" >&2; exit 2; }
[[ "$RELEASE" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "invalid --release: $RELEASE" >&2; exit 2; }
ENROLL_SECRET_NAME="${RELEASE}-enrollment"
[[ "$IMAGE_TAG" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || { echo "invalid --image-tag: $IMAGE_TAG" >&2; exit 2; }
[[ "$REPOSITORY" =~ ^[A-Za-z0-9._:/-]+$ ]] || { echo "invalid --repository: $REPOSITORY" >&2; exit 2; }
if [[ -n "$IMAGE_PULL_SECRET" ]]; then
  [[ "$IMAGE_PULL_SECRET" =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || { echo "invalid --image-pull-secret: $IMAGE_PULL_SECRET" >&2; exit 2; }
fi
if [[ -z "$CLUSTER_ROLE" ]]; then
  if [[ "$PRIVILEGED" -eq 0 ]]; then
    CLUSTER_ROLE="edit"
  else
    CLUSTER_ROLE="cluster-admin"
  fi
fi
[[ "$CLUSTER_ROLE" =~ ^[A-Za-z0-9]([-A-Za-z0-9_.:]{0,251}[A-Za-z0-9])?$ ]] || { echo "invalid --cluster-role: $CLUSTER_ROLE" >&2; exit 2; }

if [[ -n "$VERSION" ]]; then
  [[ "$VERSION" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || { echo "invalid --version: $VERSION" >&2; exit 2; }
fi

PULL_POLICY="Always"
if [[ -n "$DIGEST" ]]; then
  [[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "--digest must match sha256:<64-hex>" >&2; exit 2; }
  PULL_POLICY="IfNotPresent"
fi

if [[ "$PRIVILEGED" -eq 0 && -z "$RBAC_NAMESPACES" ]]; then
  echo "--rbac-namespaces is required with --no-privileged" >&2
  exit 2
fi

if [[ -n "$ENROLL_TOKEN_FILE" ]]; then
  test -s "$ENROLL_TOKEN_FILE" || { echo "--enroll-token-file is missing or empty: $ENROLL_TOKEN_FILE" >&2; exit 2; }
fi

command -v helm >/dev/null 2>&1 || { echo "helm not found" >&2; exit 1; }
command -v kubectl >/dev/null 2>&1 || { echo "kubectl not found" >&2; exit 1; }

TMP_DIR="$(mktemp -d)"
cleanup() { rm -rf "$TMP_DIR"; }
trap cleanup EXIT

# Resolve the Helm chart directory (explicit > current checkout > latest v0.3.* tag on remote).
if [[ -z "$CHART_DIR" ]]; then
  SCRIPT_DIR=""
  if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  fi
  if [[ -n "$SCRIPT_DIR" && -f "${SCRIPT_DIR}/../deploy/helm/doops-agent/Chart.yaml" ]]; then
    CHART_DIR="${SCRIPT_DIR}/../deploy/helm/doops-agent"
  else
    command -v git >/dev/null 2>&1 || { echo "git is required to fetch the Helm chart" >&2; exit 1; }
    if [[ -z "$VERSION" ]]; then
      VERSION="$(git ls-remote --tags --refs "$REPO_URL" | awk -F/ '{print $NF}' | grep -E '^v0\.3\.[0-9]+$' | sort -V | tail -n 1 || true)"
      [[ -n "$VERSION" ]] || { echo "failed to resolve latest v0.3.* chart tag from $REPO_URL; pass --version" >&2; exit 1; }
    fi
    echo "=== fetching doops-agent Helm chart (${VERSION}) ==="
    git clone --depth 1 --branch "$VERSION" "$REPO_URL" "$TMP_DIR/repo"
    CHART_DIR="$TMP_DIR/repo/backend/deploy/helm/doops-agent"
  fi
fi
test -f "$CHART_DIR/Chart.yaml" || { echo "Chart.yaml not found in $CHART_DIR" >&2; exit 1; }

VALUES_FILE="$TMP_DIR/values.yaml"
{
  cat <<EOF
image:
  repository: "${REPOSITORY}"
  tag: "${IMAGE_TAG}"
  digest: "${DIGEST}"
  pullPolicy: "${PULL_POLICY}"

workload:
  name: "${RELEASE}"
  selectorLabels:
    app: "${RELEASE}"
EOF
  if [[ -n "$IMAGE_PULL_SECRET" ]]; then
    cat <<EOF

imagePullSecrets:
  - name: "${IMAGE_PULL_SECRET}"
EOF
  fi
  cat <<EOF

kubeconfig:
  source: serviceAccount

serviceAccount:
  name: "${RELEASE}"

rbac:
  create: true
  clusterRole: "${CLUSTER_ROLE}"
EOF
  if [[ -n "$RBAC_NAMESPACES" ]]; then
    echo "  namespaces:"
    IFS=',' read -r -a _ns_list <<< "$RBAC_NAMESPACES"
    for _ns in "${_ns_list[@]}"; do
      _ns_trim="${_ns//[[:space:]]/}"
      if [[ -n "$_ns_trim" ]]; then
        [[ "$_ns_trim" =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || { echo "invalid namespace in --rbac-namespaces: $_ns_trim" >&2; exit 2; }
        echo "    - \"${_ns_trim}\""
      fi
    done
  fi
  cat <<EOF

gateway:
  url: "${GATEWAY_URL}"
  cluster: "${CLUSTER}"
  instance: "${INSTANCE}"
EOF
  if [[ -n "$ENROLL_TOKEN_FILE" ]]; then
    cat <<EOF
  enrollmentTokenSecret: ${ENROLL_SECRET_NAME}
  enrollmentTokenKey: token
EOF
  else
    cat <<EOF
  enrollmentTokenSecret: ""
  enrollmentTokenKey: token
EOF
  fi
  if [[ "$PRIVILEGED" -eq 1 ]]; then
    cat <<EOF

hostAccess:
  enabled: true
securityContext:
  privileged: true
EOF
  else
    cat <<EOF

hostAccess:
  enabled: false
securityContext:
  privileged: false
EOF
  fi
  cat <<EOF

resources:
  requests:
    cpu: 250m
    memory: 512Mi
  limits:
    cpu: "2"
    memory: 2Gi
EOF
} > "$VALUES_FILE"

if [[ "$DRY_RUN" -eq 1 ]]; then
  helm template "$RELEASE" "$CHART_DIR" -n "$NAMESPACE" -f "$VALUES_FILE"
  exit 0
fi

if ! kubectl version --request-timeout=10s >/dev/null 2>&1; then
  echo "Kubernetes API is unreachable" >&2
  exit 1
fi

if [[ "$CLEANUP_LEGACY" -eq 1 ]]; then
  echo "=== cleaning up legacy non-Helm resources for ${RELEASE} in ${NAMESPACE} ==="
  dep_owner="$(kubectl -n "$NAMESPACE" get deployment "$RELEASE" -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)"
  if [[ -n "$(kubectl -n "$NAMESPACE" get deployment "$RELEASE" --ignore-not-found -o name 2>/dev/null || true)" && "$dep_owner" != "$RELEASE" ]]; then
    kubectl -n "$NAMESPACE" delete deployment "$RELEASE" --ignore-not-found
  fi
  if [[ "$RELEASE" == "doops-agent" ]]; then
    kubectl -n "$NAMESPACE" delete pod doops-adopt-run --ignore-not-found
    kubectl -n "$NAMESPACE" delete configmap doops-entrypoint --ignore-not-found
  fi
  # Force-delete only pods matching this release's app label that are stuck terminating or failed/pending.
  while IFS=$'\t' read -r pod_name phase del_ts; do
    [[ -z "$pod_name" ]] && continue
    if [[ -n "$del_ts" || "$phase" == "Failed" || "$phase" == "Pending" ]]; then
      kubectl -n "$NAMESPACE" delete pod "$pod_name" --grace-period=0 --force --ignore-not-found || true
      if kubectl -n "$NAMESPACE" get pod "$pod_name" >/dev/null 2>&1; then
        kubectl -n "$NAMESPACE" patch pod "$pod_name" --type=merge -p '{"metadata":{"finalizers":null}}' || true
      fi
    fi
  done < <(kubectl -n "$NAMESPACE" get pods -l "app=${RELEASE}" -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.phase}{"\t"}{.metadata.deletionTimestamp}{"\n"}{end}' 2>/dev/null || true)

  # Release unmanaged SA / CRB only when not already owned by this Helm release.
  sa_owner="$(kubectl -n "$NAMESPACE" get serviceaccount "$RELEASE" -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)"
  if [[ -n "$(kubectl -n "$NAMESPACE" get serviceaccount "$RELEASE" --ignore-not-found -o name 2>/dev/null || true)" && "$sa_owner" != "$RELEASE" ]]; then
    kubectl -n "$NAMESPACE" delete serviceaccount "$RELEASE" --ignore-not-found
  fi
  crb_owner="$(kubectl get clusterrolebinding "$RELEASE" -o jsonpath='{.metadata.annotations.meta\.helm\.sh/release-name}' 2>/dev/null || true)"
  if [[ -n "$(kubectl get clusterrolebinding "$RELEASE" --ignore-not-found -o name 2>/dev/null || true)" && "$crb_owner" != "$RELEASE" ]]; then
    kubectl delete clusterrolebinding "$RELEASE" --ignore-not-found
  fi
fi

kubectl create namespace "$NAMESPACE" --dry-run=client -o yaml | kubectl apply -f -

if [[ -n "$ENROLL_TOKEN_FILE" ]]; then
  echo "=== updating enrollment Secret ${ENROLL_SECRET_NAME} ==="
  CLEAN_TOK="$TMP_DIR/enroll.token"
  umask 077
  tr -d '\r\n ' < "$ENROLL_TOKEN_FILE" > "$CLEAN_TOK"
  chmod 600 "$CLEAN_TOK"
  test -s "$CLEAN_TOK" || { echo "enrollment token file contains no token data" >&2; exit 2; }
  kubectl -n "$NAMESPACE" create secret generic "$ENROLL_SECRET_NAME" \
    --from-file=token="$CLEAN_TOK" \
    --dry-run=client -o yaml | kubectl apply -f -
fi

echo "=== installing ${RELEASE} (${CLUSTER}/${INSTANCE}) -> ${GATEWAY_URL} (image=${REPOSITORY}:${IMAGE_TAG}${DIGEST:+@${DIGEST}}) ==="
helm upgrade --install "$RELEASE" "$CHART_DIR" \
  -n "$NAMESPACE" --create-namespace \
  -f "$VALUES_FILE"

kubectl -n "$NAMESPACE" rollout status "deployment/${RELEASE}" --timeout=240s
kubectl -n "$NAMESPACE" get pods -l "app=${RELEASE}" -o wide
kubectl -n "$NAMESPACE" get pod -l "app=${RELEASE}" -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.phase}{"\t"}{.status.containerStatuses[0].ready}{"\t"}{.status.containerStatuses[0].imageID}{"\n"}{end}'
kubectl -n "$NAMESPACE" logs "deploy/${RELEASE}" --tail=25 || true
