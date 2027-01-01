#!/bin/sh
# Deterministic DoSql health inspection entrypoint for DoOps Monitor Runner.
# Always invokes the hard read-only dosql-read wrapper and emits EvidenceEnvelope JSON.
set -eu
SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
exec "${SCRIPT_DIR}/dosql-read" --mode inspect "$@"
