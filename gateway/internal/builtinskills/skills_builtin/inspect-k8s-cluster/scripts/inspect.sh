#!/usr/bin/env sh
set -eu
case "$0" in
  */*) SCRIPT_DIR=${0%/*} ;;
  *) SCRIPT_DIR=. ;;
esac
SCRIPT_DIR=$(CDPATH='' cd -- "${SCRIPT_DIR:-/}" && pwd)
if ! command -v kubectl >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1; then
  exec sh "$SCRIPT_DIR/fallback.sh"
fi
exec python3 "$SCRIPT_DIR/collect.py"
