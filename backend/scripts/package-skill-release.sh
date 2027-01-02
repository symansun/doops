#!/usr/bin/env bash
set -euo pipefail

# Package the self-contained operator Skill bundle (skills/doops/ + real
# backend/scripts/install.sh + MANIFEST) for a GitHub Release.
ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
RELEASE_DIR="${1:?usage: package-skill-release.sh <release-dir>}"

if [[ ! -f "${ROOT_DIR}/skills/doops/SKILL.md" ]]; then
  echo "missing skills/doops/SKILL.md" >&2
  exit 1
fi
if [[ ! -f "${ROOT_DIR}/backend/scripts/install.sh" ]]; then
  echo "missing backend/scripts/install.sh" >&2
  exit 1
fi

SKILL_COMMIT="${DOOPS_SKILL_COMMIT:-${DOOPS_CLI_COMMIT:-$(git -C "${ROOT_DIR}" rev-parse HEAD 2>/dev/null || true)}}"
if ! printf '%s\n' "${SKILL_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'; then
  echo "DOOPS_SKILL_COMMIT must be a full 40-character commit SHA (got: ${SKILL_COMMIT:-<empty>})" >&2
  exit 1
fi

if [[ -n "${DOOPS_SKILL_VERSION:-}" ]]; then
  SKILL_VERSION="${DOOPS_SKILL_VERSION}"
elif [[ -n "${DOOPS_CLI_VERSION:-}" ]]; then
  SKILL_VERSION="${DOOPS_CLI_VERSION}"
else
  SKILL_VERSION="$(git -C "${ROOT_DIR}" describe --tags --exact-match "${SKILL_COMMIT}" 2>/dev/null || printf 'dev')"
fi
if [[ -z "${SKILL_VERSION}" ]]; then
  echo "DOOPS_SKILL_VERSION must not be empty" >&2
  exit 1
fi

mkdir -p "${RELEASE_DIR}"
staging="$(mktemp -d "${TMPDIR:-/tmp}/doops-skill.XXXXXX")"
trap 'rm -rf "${staging}"' EXIT
mkdir -p "${staging}/skills" "${staging}/scripts"

cp "${ROOT_DIR}/skills/doops/SKILL.md" "${staging}/skills/SKILL.md"
if [[ -d "${ROOT_DIR}/skills/doops/agents" ]]; then
  cp -R "${ROOT_DIR}/skills/doops/agents" "${staging}/skills/agents"
fi
if [[ -d "${ROOT_DIR}/skills/doops/references" ]]; then
  cp -R "${ROOT_DIR}/skills/doops/references" "${staging}/skills/references"
fi
# Clean macOS AppleDouble / Finder metadata if present in local checkouts.
find "${staging}/skills" \( -name '._*' -o -name '.DS_Store' \) -delete

cp "${ROOT_DIR}/backend/scripts/install.sh" "${staging}/scripts/install.sh"
chmod 0755 "${staging}/scripts/install.sh"

cat >"${staging}/MANIFEST" <<EOF
release=${SKILL_VERSION}
commit=${SKILL_COMMIT}
contract=doops.sh/cli-contract/v3
EOF

# Do not add macOS AppleDouble (._*) metadata entries to the portable bundle.
COPYFILE_DISABLE=1 tar -C "${staging}" -czf "${RELEASE_DIR}/doops-skill.tar.gz" MANIFEST skills scripts/install.sh

hash_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${file}" | awk '{print $1}'
  else
    shasum -a 256 "${file}" | awk '{print $1}'
  fi
}

checksums="${RELEASE_DIR}/checksums.txt"
if [[ -f "${checksums}" ]]; then
  # Keep the CLI/Gateway entries intact and make reruns idempotent.
  grep -v '[[:space:]]doops-skill\.tar\.gz$' "${checksums}" > "${checksums}.tmp" || true
  mv "${checksums}.tmp" "${checksums}"
fi
printf '%s  doops-skill.tar.gz\n' "$(hash_file "${RELEASE_DIR}/doops-skill.tar.gz")" >> "${checksums}"
echo "packaged self-contained doops-skill.tar.gz (release=${SKILL_VERSION} commit=${SKILL_COMMIT})"
