#!/bin/bash
# Restores the original Conductor sidecar wrapper script.
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")" && pwd)"
CONDUCTOR_BIN="$HOME/Library/Application Support/com.conductor.app/bin"
WRAPPER="$CONDUCTOR_BIN/sidecar"
WRAPPER_BACKUP="$PROJECT_DIR/backups/sidecar.original"

log()  { printf "%s %s\n" "[uninstall]" "$*"; }
fail() { printf "%s %s\n" "[uninstall] ERROR:" "$*" >&2; exit 1; }

if pgrep -x "conductor" >/dev/null 2>&1; then
  fail "Conductor.app is running. Quit it first (Cmd-Q) and retry."
fi
if pgrep -f "conductor-runtime sidecar" >/dev/null 2>&1; then
  fail "A sidecar process is still alive."
fi

[ -f "$WRAPPER_BACKUP" ] || fail "no backup at $WRAPPER_BACKUP — nothing to restore"

log "restoring original wrapper script"
cp -p "$WRAPPER_BACKUP" "$WRAPPER"
chmod +x "$WRAPPER"

# Clean up sockets.
rm -f /tmp/hohoho-harness.sock 2>/dev/null || true

log "✓ restored. Relaunch Conductor.app."
