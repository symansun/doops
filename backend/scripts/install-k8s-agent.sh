#!/usr/bin/env bash
# Standard one-command Kubernetes installer for doops-agent using the official
# Helm chart (backend/deploy/helm/doops-agent).
#
# Usage (open registration Gateway, no token required):
#   bash backend/scripts/install-k8s-agent.sh \
#     --gateway https://doops.example.com \
#     --cluster my-cluster --instance my-instance
#
# Or directly via curl (fetches the matching tag's Helm chart automatically):
#   curl -fsSL https://raw.githubusercontent.com/symansun/doops/main/backend/scripts/install-k8s-agent.sh | \
#     bash -s -- --gateway https://doops.example.com --cluster my-cluster --instance my-instance
#
# Optional flags:
#   --namespace <ns>            Target namespace (default: doops-system)
#   --release <name>            Helm release & workload name (default: doops-agent)
#   --version <tag>             Chart/image release tag (default: v0.3.329)
#   --repository <repo>         Container repository (default: docker.cnb.cool/l8ai/ai/doops.sh)
#   --digest <sha256:...>       Immutable image digest (defaults to the verified digest for v0.3.329)
#   --image-pull-secret <name>  Existing imagePullSecret name in target namespace
#   --enroll-token-file <path>  File containing enrollment token (only needed for locked/strict Gateways)
#   --cleanup-legacy            Remove non-Helm doops-agent deployment, doops-adopt-run, old entrypoint CM,
#                               stuck Terminating doops-agent pods, and unmanaged SA/CRB before installing
#   --no-privileged             Disable hostAccess and privileged mode (requires --rbac-namespaces)
#   --rbac-namespaces <ns,...>  Comma-separated namespaces when using --no-privileged
#   --chart-dir <path>          Use a local doops-agent Helm chart directory instead of cloning
#   --repo-url <url>            Git URL to fetch the Helm chart from (default: https://cnb.cool/l8ai/ai/doops.sh.git)
#   --dry-run                   Render and validate Helm manifests without modifying the cluster
set -euo pipefail

DEFAULT_VERSION="v0.3.329"
DEFAULT_REPOSITORY="docker.cnb.cool/l8ai/ai/doops.sh"
DEFAULT_DIGEST="sha256:062a121b28314d23cc0c104ada7b040e770f7d58b49d6d7032c446c44a68f34e"
DEFAULT_REPO_URL="https://cnb.cool/l8ai/ai/doops.sh.git"

GATEWAY_URL=""
CLUSTER=""
INSTANCE=""
NAMESPACE="doops-system"
RELEASE="doops-agent"
VERSION="$DEFAULT_VERSION"
REPOSITORY="$DEFAULT_REPOSITORY"
DIGEST=""
IMAGE_PULL_SECRET=""
ENROLL_TOKEN_FILE=""
ENROLL_SECRET_NAME="doops-agent-enrollment"
CLEANUP_LEGACY=0
PRIVILEGED=1
RBAC_NAMESPACES=""
CHART_DIR=""
REPO_URL="$DEFAULT_REPO_URL"
DRY_RUN=0

usage() {
  sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'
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
    --digest) DIGEST="${2:-}"; shift 2 ;;
    --image-pull-secret) IMAGE_PULL_SECRET="${2:-}"; shift 2 ;;
    --enroll-token-file) ENROLL_TOKEN_FILE="${2:-}"; shift 2 ;;
    --cleanup-legacy) CLEANUP_LEGACY=1; shift ;;
    --no-privileged) PRIVILEGED=0; shift ;;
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
[[ "$VERSION" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$ ]] || { echo "invalid --version: $VERSION" >&2; exit 2; }

if [[ -z "$DIGEST" ]]; then
  if [[ "$VERSION" == "$DEFAULT_VERSION" ]]; then
    DIGEST="$DEFAULT_DIGEST"
  else
    echo "--digest is required when overriding --version away from $DEFAULT_VERSION" >&2
    exit 2
  fi
fi
[[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "--digest must match sha256:<64-hex>" >&2; exit 2; }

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

# Resolve the Helm chart directory (explicit > current checkout > git clone tag).
if [[ -z "$CHART_DIR" ]]; then
  SCRIPT_DIR=""
  if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  fi
  if [[ -n "$SCRIPT_DIR" && -f "${SCRIPT_DIR}/../deploy/helm/doops-agent/Chart.yaml" ]]; then
    CHART_DIR="${SCRIPT_DIR}/../deploy/helm/doops-agent"
  else
    command -v git >/dev/null 2>&1 || { echo "git is required to fetch the Helm chart" >&2; exit 1; }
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
  repository: ${REPOSITORY}
  tag: ${VERSION}
  digest: ${DIGEST}
  pullPolicy: IfNotPresent

workload:
  name: ${RELEASE}
EOF
  if [[ -n "$IMAGE_PULL_SECRET" ]]; then
    cat <<EOF

imagePullSecrets:
  - name: ${IMAGE_PULL_SECRET}
EOF
  fi
  cat <<EOF

kubeconfig:
  source: serviceAccount

serviceAccount:
  name: ${RELEASE}

rbac:
  create: true
  clusterRole: cluster-admin
EOF
  if [[ -n "$RBAC_NAMESPACES" ]]; then
    echo "  namespaces:"
    IFS=',' read -r -a _ns_list <<< "$RBAC_NAMESPACES"
    for _ns in "${_ns_list[@]}"; do
      _ns_trim="${_ns//[[:space:]]/}"
      [[ -n "$_ns_trim" ]] && echo "    - ${_ns_trim}"
    done
  fi
  cat <<EOF

gateway:
  url: ${GATEWAY_URL}
  cluster: ${CLUSTER}
  instance: ${INSTANCE}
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
  echo "=== cleaning up legacy non-Helm resources in ${NAMESPACE} ==="
  kubectl -n "$NAMESPACE" delete deployment "$RELEASE" --ignore-not-found
  kubectl -n "$NAMESPACE" delete pod doops-adopt-run --ignore-not-found
  kubectl -n "$NAMESPACE" delete configmap doops-entrypoint --ignore-not-found
  # Force-delete any legacy doops-agent pods stuck in Terminating or ImagePullBackOff.
  while IFS=$'\t' read -r pod_name phase del_ts; do
    [[ -z "$pod_name" ]] && continue
    if [[ -n "$del_ts" || "$phase" == "Failed" || "$phase" == "Pending" ]]; then
      kubectl -n "$NAMESPACE" delete pod "$pod_name" --grace-period=0 --force --ignore-not-found || true
      if kubectl -n "$NAMESPACE" get pod "$pod_name" >/dev/null 2>&1; then
        kubectl -n "$NAMESPACE" patch pod "$pod_name" --type=merge -p '{"metadata":{"finalizers":null}}' || true
      fi
    fi
  done < <(kubectl -n "$NAMESPACE" get pods -l app=doops-agent -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.phase}{"\t"}{.metadata.deletionTimestamp}{"\n"}{end}' 2>/dev/null || true)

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

echo "=== installing ${RELEASE} (${CLUSTER}/${INSTANCE}) -> ${GATEWAY_URL} ==="
helm upgrade --install "$RELEASE" "$CHART_DIR" \
  -n "$NAMESPACE" --create-namespace \
  -f "$VALUES_FILE"

kubectl -n "$NAMESPACE" rollout status "deployment/${RELEASE}" --timeout=240s
kubectl -n "$NAMESPACE" get pods -l app=doops-agent -o wide
kubectl -n "$NAMESPACE" get pod -l app=doops-agent -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.phase}{"\t"}{.status.containerStatuses[0].ready}{"\t"}{.status.containerStatuses[0].imageID}{"\n"}{end}'
kubectl -n "$NAMESPACE" logs "deploy/${RELEASE}" --tail=25 || true
