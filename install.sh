#!/bin/bash
# Installs hohoho-proxy by replacing Conductor's `bin/sidecar` wrapper script.
#
# Conductor invokes `bin/sidecar` (a 103-byte shell wrapper that exec's into
# `bin/conductor-runtime sidecar`) when it spawns its sidecar. Conductor
# verifies binaries by comparing each file's (size, mtime) against the
# canonical values from the app bundle and re-extracts on mismatch — so
# our replacement wrapper must be exactly 103 bytes with mtime matching
# the original.
#
# We do NOT touch `conductor-runtime` itself (it's code-signed; we don't
# want to mess with the bundle binary or trigger codesign rejection). The
# original `conductor-runtime` stays in place and is invoked as a child of
# our proxy.

set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")" && pwd)"
CONDUCTOR_BIN="$HOME/Library/Application Support/com.conductor.app/bin"
WRAPPER="$CONDUCTOR_BIN/sidecar"
WRAPPER_BACKUP="$PROJECT_DIR/backups/sidecar.original"
PROXY_BIN="$PROJECT_DIR/bin/hohoho-proxy"
BACKUP_DIR="$PROJECT_DIR/backups"

# Original wrapper's expected size and mtime (from .bin-source-markers.json).
EXPECTED_SIZE=103
EXPECTED_MTIME_S=1777679663  # 1777679663000 ms / 1000

log()  { printf "%s %s\n" "[install]" "$*"; }
fail() { printf "%s %s\n" "[install] ERROR:" "$*" >&2; exit 1; }

# 1. Sanity checks.
[ -d "$CONDUCTOR_BIN" ] || fail "Conductor app dir not found: $CONDUCTOR_BIN"
[ -x "$PROXY_BIN" ]    || fail "Proxy binary not built. Run: cd $PROJECT_DIR && go build -o bin/hohoho-proxy ./cmd/hohoho-proxy"
[ -f "$WRAPPER" ]      || fail "Conductor wrapper script not found: $WRAPPER"

if pgrep -x "conductor" >/dev/null 2>&1; then
  fail "Conductor.app is running. Quit it first (Cmd-Q) and retry."
fi
if pgrep -f "conductor-runtime sidecar" >/dev/null 2>&1; then
  fail "A sidecar process is still alive (PIDs: $(pgrep -f 'conductor-runtime sidecar' | tr '\n' ' '))"
fi

mkdir -p "$BACKUP_DIR"

# 2. Verify the wrapper currently matches the expected size (so we know
# we're operating on a stock Conductor install).
actual_size=$(stat -f %z "$WRAPPER")
if [ "$actual_size" != "$EXPECTED_SIZE" ]; then
  # If our backup already exists and the current matches our generated proxy
  # wrapper, we're already installed.
  if [ -f "$WRAPPER_BACKUP" ]; then
    log "wrapper size is $actual_size (not stock $EXPECTED_SIZE) — assuming already installed"
  else
    fail "wrapper at $WRAPPER is $actual_size bytes but expected $EXPECTED_SIZE — refusing to overwrite an unknown file"
  fi
fi

# 3. Back up the original wrapper if we haven't yet.
if [ ! -f "$WRAPPER_BACKUP" ]; then
  log "backing up original wrapper → $WRAPPER_BACKUP"
  cp -p "$WRAPPER" "$WRAPPER_BACKUP"
fi

# 4. Generate a 103-byte replacement wrapper that calls our proxy.
log "generating proxy wrapper (must be exactly $EXPECTED_SIZE bytes)"
python3 - "$WRAPPER" "$PROXY_BIN" "$EXPECTED_SIZE" <<'PY'
import sys, os
out_path, proxy_path, target_size = sys.argv[1], sys.argv[2], int(sys.argv[3])

shebang = "#!/bin/sh\n"
exec_line = f'exec {proxy_path} sidecar "$@"\n'
non_pad = shebang + exec_line
pad_len = target_size - len(non_pad)
if pad_len < 4:
    raise SystemExit(f"target_size {target_size} too small for proxy_path {proxy_path}: minimum {len(non_pad) + 4}")
# Pad with a comment line: "# " + (pad_len - 3) chars + "\n"
comment = "# " + ("x" * (pad_len - 3)) + "\n"
content = shebang + comment + exec_line[len(shebang):] if False else shebang + comment + f'exec {proxy_path} sidecar "$@"\n'
# Recompute to be safe:
content = shebang + comment + f'exec {proxy_path} sidecar "$@"\n'
assert len(content) == target_size, f"got {len(content)}, want {target_size}\n--\n{content}\n--"
with open(out_path, "w") as f:
    f.write(content)
os.chmod(out_path, 0o755)
PY

# 5. Set mtime on the new wrapper to match the manifest's expected value.
log "setting wrapper mtime to match manifest ($EXPECTED_MTIME_S)"
python3 -c "import os, sys; ts = int(sys.argv[1]); os.utime(sys.argv[2], (ts, ts))" "$EXPECTED_MTIME_S" "$WRAPPER"

# 6. Verify.
final_size=$(stat -f %z "$WRAPPER")
final_mtime=$(stat -f %m "$WRAPPER")
[ "$final_size" = "$EXPECTED_SIZE" ]   || fail "post-install size mismatch: got $final_size, want $EXPECTED_SIZE"
[ "$final_mtime" = "$EXPECTED_MTIME_S" ] || fail "post-install mtime mismatch: got $final_mtime, want $EXPECTED_MTIME_S"

cat <<EOF

✓ proxy wrapper installed.

  Backup       → $WRAPPER_BACKUP
  Active hook  → $WRAPPER (size=$final_size, mtime=$final_mtime)
  Proxy binary → $PROXY_BIN
  conductor-runtime: untouched (still original signed binary)

Next:
  1. Launch Conductor.app
  2. tail -f /tmp/hohoho-proxy.log     (in another terminal)
  3. The GUI should work normally
  4. Test: $PROJECT_DIR/bin/hohoho list
       and: $PROJECT_DIR/bin/hohoho send <workspace> "ping"

To restore: $PROJECT_DIR/uninstall.sh
EOF
