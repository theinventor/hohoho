#!/usr/bin/env python3
"""
patch-bundle.py — patches the JS init script embedded in Conductor's signed
Mach-O binary to install our bootstrap.

The init script we replace lives in /Applications/Conductor.app/Contents/MacOS/conductor
and starts with:

    ;(function () {
      function toggleDevtoolsHotkey() { ... }
      ...
    })()

It's 722 bytes. We replace it with a same-size bootstrap that walks the React
fiber tree to find the workspaceService singleton, stashes it on window, and
polls workspaceService.refreshWorkspaces() every 2 seconds — making the GUI
sidebar pick up DB changes (like new workspaces created via `hohoho new`)
without any other intervention.

Usage:
  patch-bundle.py install          # backup + patch
  patch-bundle.py uninstall        # restore from backup
  patch-bundle.py status           # show current state

Note: modifying the binary breaks its code signature. Tested empirically
that Conductor still launches because:
  - Gatekeeper only checks at first launch / quarantine
  - Hardened runtime validates loaded dylibs but not data pages
  - The init script lives in __TEXT but as static data, not executable code

If a Conductor auto-update overwrites the binary, re-run `install`.
"""

from __future__ import annotations
import os
import sys
import hashlib
from pathlib import Path

CONDUCTOR_BIN = Path("/Applications/Conductor.app/Contents/MacOS/conductor")

# Backups live next to this script, regardless of where the repo is cloned.
# Resolves correctly even under sudo (which would otherwise give /var/root for
# Path.home()).
SCRIPT_DIR = Path(__file__).resolve().parent
BACKUP_DIR = SCRIPT_DIR / "backups"
BACKUP_PATH = BACKUP_DIR / "conductor-binary-init-script.bin"
META_PATH = BACKUP_DIR / "conductor-binary-init-script.meta"

# Unique start marker — only one occurrence in the binary.
START_MARKER = b';(function () {\n  function toggleDevtoolsHotkey'
# Closing marker. The original init script ends with this exact sequence.
END_MARKER = b'  }\n})()\n'

# Our replacement script. Walks React fiber tree to find the workspaceService
# (which has refreshWorkspaces method), stashes on window.__hohohoWS, and
# polls refreshWorkspaces() every 2 seconds so DB changes appear in the GUI.
BOOTSTRAP = (
    ";(function(){"
    "function f(){"
    "var r=document.querySelector('#root')||document.body.firstElementChild;"
    "if(!r)return;"
    "var v=new WeakSet,s=[],q,h,c,o,k;"
    "for(k in r)(k[2]==='r')&&s.push(r[k]);"
    "while(s.length){"
    "q=s.pop();"
    "if(!q||v.has(q))continue;"
    "v.add(q);"
    "c=[q.memoizedProps,q.stateNode];"
    "for(h=q.memoizedState;h;h=h.next){"
    "c.push(h.memoizedState);"
    "h.queue&&c.push(h.queue.lastRenderedState)"
    "}"
    "for(o of c)if(o&&typeof o.refreshWorkspaces==='function')return o;"
    "if(q.child)s.push(q.child);"
    "if(q.sibling)s.push(q.sibling)"
    "}"
    "}"
    "function b(){"
    "var w=f();"
    "if(!w){setTimeout(b,300);return}"
    "window.__hohohoWS=w;"
    "setInterval(function(){w.refreshWorkspaces()},2000)"
    "}"
    "setTimeout(b,1500)"
    "})()"
)


def _find_init_script(data: bytes) -> tuple[int, int]:
    start = data.find(START_MARKER)
    if start == -1:
        raise SystemExit(
            f"start marker not found in {CONDUCTOR_BIN} — Conductor version drifted; "
            "update START_MARKER in patch-bundle.py"
        )
    if data.find(START_MARKER, start + 1) != -1:
        raise SystemExit("start marker appears more than once — refusing")
    end_off = data.find(END_MARKER, start)
    if end_off == -1:
        raise SystemExit("end marker not found after start — script structure changed")
    end = end_off + len(END_MARKER)
    return start, end


def _build_replacement(target_size: int) -> bytes:
    body = BOOTSTRAP.encode("utf-8")
    if len(body) > target_size:
        raise SystemExit(
            f"bootstrap is {len(body)} bytes but only {target_size} are available — "
            "shrink BOOTSTRAP in patch-bundle.py"
        )
    pad_len = target_size - len(body)
    if pad_len == 0:
        return body
    # Pad with spaces and a final newline so the slice still parses cleanly
    # and looks tidy if anyone hexdumps it.
    return body + (b" " * (pad_len - 1)) + b"\n"


def _is_already_patched(slot: bytes) -> bool:
    return slot.startswith(b";(function(){function f(){var r=document.querySelector")


def cmd_install() -> int:
    if not CONDUCTOR_BIN.exists():
        raise SystemExit(f"binary not found: {CONDUCTOR_BIN}")
    BACKUP_DIR.mkdir(parents=True, exist_ok=True)

    data = CONDUCTOR_BIN.read_bytes()
    start, end = _find_init_script(data)
    size = end - start
    current_slot = data[start:end]

    if _is_already_patched(current_slot):
        print(f"[install] already patched ({size} bytes); no change.")
        return 0

    # Backup the original slot if not done already.
    if not BACKUP_PATH.exists():
        BACKUP_PATH.write_bytes(current_slot)
        sha = hashlib.sha256(current_slot).hexdigest()
        META_PATH.write_text(
            f"binary={CONDUCTOR_BIN}\noffset={start}\nsize={size}\nsha256={sha}\n"
        )
        print(f"[install] backed up original slot ({size} bytes) → {BACKUP_PATH}")
    else:
        # Verify backup matches what we expect; if not, the backup is from a
        # previous Conductor version. Save a dated copy and overwrite.
        existing = BACKUP_PATH.read_bytes()
        if existing != current_slot:
            ts = __import__("time").strftime("%Y%m%d_%H%M%S")
            dated = BACKUP_DIR / f"conductor-binary-init-script.{ts}.bin"
            dated.write_bytes(current_slot)
            BACKUP_PATH.write_bytes(current_slot)
            print(f"[install] backup drifted (Conductor self-update?) — saved old copy to {dated}")

    replacement = _build_replacement(size)
    assert len(replacement) == size

    # Atomic write: copy → patch → rename. Preserve original ownership/perms.
    orig_stat = CONDUCTOR_BIN.stat()
    tmp = CONDUCTOR_BIN.with_suffix(".hohoho.tmp")
    new = bytearray(data)
    new[start:end] = replacement
    tmp.write_bytes(bytes(new))
    os.chmod(tmp, orig_stat.st_mode & 0o7777)
    try:
        os.chown(tmp, orig_stat.st_uid, orig_stat.st_gid)
    except PermissionError:
        pass  # not running as root; skip
    os.replace(tmp, CONDUCTOR_BIN)

    print(f"[install] patched {CONDUCTOR_BIN} (slot @ {start}, {size} bytes)")
    print("[install] relaunch Conductor for the bootstrap to take effect")
    return 0


def cmd_uninstall() -> int:
    if not BACKUP_PATH.exists():
        raise SystemExit(f"no backup at {BACKUP_PATH} — already uninstalled?")
    if not CONDUCTOR_BIN.exists():
        raise SystemExit(f"binary not found: {CONDUCTOR_BIN}")

    data = CONDUCTOR_BIN.read_bytes()
    original = BACKUP_PATH.read_bytes()

    # The backup tells us what the original script was. We need to find where it
    # CURRENTLY lives in the binary. Use the same start-marker search as install,
    # since our patched script does NOT start with the original marker.
    start = data.find(START_MARKER)
    if start == -1:
        # We must be patched — find OUR marker and restore.
        patched_marker = b";(function(){function f(){var r=document.querySelector"
        start = data.find(patched_marker)
        if start == -1:
            raise SystemExit("can't locate the patched slot to restore")
        end = start + len(original)
    else:
        # Already pristine — nothing to do.
        print("[uninstall] binary already pristine; no change.")
        return 0

    # Restore. Preserve original ownership/perms.
    orig_stat = CONDUCTOR_BIN.stat()
    tmp = CONDUCTOR_BIN.with_suffix(".hohoho.tmp")
    new = bytearray(data)
    new[start:start + len(original)] = original
    tmp.write_bytes(bytes(new))
    os.chmod(tmp, orig_stat.st_mode & 0o7777)
    try:
        os.chown(tmp, orig_stat.st_uid, orig_stat.st_gid)
    except PermissionError:
        pass
    os.replace(tmp, CONDUCTOR_BIN)

    print(f"[uninstall] restored original init script to {CONDUCTOR_BIN}")
    print("[uninstall] relaunch Conductor")
    return 0


def cmd_status() -> int:
    if not CONDUCTOR_BIN.exists():
        print(f"binary missing: {CONDUCTOR_BIN}")
        return 1

    data = CONDUCTOR_BIN.read_bytes()
    pristine = data.find(START_MARKER) != -1
    patched = data.find(b";(function(){function f(){var r=document.querySelector") != -1

    print(f"binary:       {CONDUCTOR_BIN}")
    print(f"binary size:  {len(data):,} bytes")
    print(f"backup:       {BACKUP_PATH}{' (exists)' if BACKUP_PATH.exists() else ' (missing)'}")
    print(f"state:        ", end="")
    if patched:
        print("PATCHED (hohoho bootstrap installed)")
    elif pristine:
        print("pristine (original Conductor init script)")
    else:
        print("UNKNOWN — neither marker found")

    if BACKUP_PATH.exists() and META_PATH.exists():
        print(f"\n--- backup metadata ---")
        print(META_PATH.read_text())
    return 0


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        return 2
    cmd = sys.argv[1]
    if cmd == "install":
        return cmd_install()
    if cmd == "uninstall":
        return cmd_uninstall()
    if cmd == "status":
        return cmd_status()
    print(f"unknown command: {cmd}")
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main() or 0)
