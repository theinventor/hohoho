# hohoho — worklog

A running record of what we learned digging through Conductor's internals,
why we built the proxy the way we did, and how things actually work behind
the GUI. This is the "why" doc — `README.md` is the "how to use" doc.

## Goal we started with

> "Send a message to a Conductor session from outside, programmatically,
> the same way typing in the chat box and hitting Enter would."

Use case: build a harness that drives Conductor workspaces autonomously —
schedule wakeups, fan out tasks across N workspaces in parallel, replace
the existing `spawn-conductor` skill with something that doesn't depend
on osascript keystroke injection.

## What Conductor actually is, architecturally

```
Conductor.app  (Tauri Rust shell + WebView)
 ├─ /bin/zsh -l × N         ← persistent shell per active workspace
 └─ conductor-runtime sidecar (the JS sidecar, Bun-bundled)
     └─ codex app-server / claude  ← the actual agent CLIs
```

- **Tauri Rust shell** owns the windows, the WebView, deep-link handling,
  and spawns the sidecar.
- **Sidecar** is a Bun-compiled JS binary at
  `~/Library/Application Support/com.conductor.app/bin/conductor-runtime`.
  It listens on a Unix domain socket, exposes a JSON-RPC 2.0 API, and
  forks the actual agent processes (`claude`, `codex`).
- **State** lives in two places:
  - `~/Library/Application Support/com.conductor.app/conductor.db` (SQLite,
    WAL mode, 200MB) — workspaces, sessions, message history.
  - `~/.claude/projects/<encoded-cwd>/<claude_session_id>.jsonl` — the
    canonical Claude Code conversation transcript per session.
- **Cloud backend** is at `https://conductor-roundhouse.fly.dev` (the
  sidecar talks to it via WebSocket; controlled by `ROUNDHOUSE_URL`).

## The bug we worked around

The sidecar's connection handler:

```javascript
handleConnection(e) {
    this.sockets.add(e);
    let n = new wc(e);
    this.rpcTunnel = n;        // unconditional overwrite
    ir.attachTunnel(n);
```

`rpcTunnel` is a **single field**. Every new UDS connection clobbers it.
All notifications (`sessionEventNotification`) and outgoing requests
(`askUserQuestion`, `toolApproval`) are sent through `this.rpcTunnel`.

If the GUI connects (becomes `rpcTunnel`), and then anyone else connects
later, the GUI **stops getting events** even though the underlying agent
processes keep working. The GUI's tab will appear frozen.

We confirmed this experimentally — connected from a Python script to send
a `query`, broke the GUI tunnel, had to quit + relaunch Conductor.

## The protocol

The sidecar UDS speaks **JSON-RPC 2.0**, newline-delimited. Method names
were extracted from `bin/sidecar-v2.bundled.js`:

| Method                       | Purpose                                  |
| ---------------------------- | ---------------------------------------- |
| `query`                      | Send a user message (this is "Enter")    |
| `cancel`                     | Cancel a session                         |
| `claudeAuth`                 | Run Claude OAuth flow                    |
| `fetchAvailableMCP`          | List MCP servers                         |
| `fetchSlashCommands`         | List slash commands available            |
| `contextUsage`               | Get token usage for a session            |
| `warmShellEnv`               | Pre-warm a workspace's shell env cache   |
| `updatePermissionMode`       | Switch plan/default                      |
| `setClaudeEditAutoAccept`    | Toggle auto-accept                       |
| `setForwardLogs`             | Toggle log forwarding                    |
| `setVerboseLogging`          | Toggle verbose logs                      |
| `resetGenerator`             | Reset/destroy a session                  |
| `crashTest`                  | Test the crash handler (don't run!)      |
| `setPostHogDistinctId`       | Set telemetry ID                         |
| `codexRollback`              | Rollback Codex turns                     |

Each request requires `params.type` to be the snake_case form of the
method name (e.g., `query` → `params.type = "query"`). The Zod parser
will tell you exactly what's missing on schema errors.

The `query` request shape (decoded from the handler):

```json
{
  "jsonrpc": "2.0", "id": 1, "method": "query",
  "params": {
    "type": "query",
    "id": "<session-uuid>",
    "agentType": "claude" | "codex",
    "prompt": "your message text",
    "options": {
      "cwd": "/path/to/worktree",
      "model": "sonnet",
      "permissionMode": "default",
      "fastMode": false,
      "requiresToolApprovals": false
    }
  }
}
```

## Binary verification & why install was tricky

Conductor verifies its bundled binaries on launch. The mechanism:

- A manifest at
  `~/Library/Application Support/com.conductor.app/.bin-source-markers.json`
  records `(size, created_ms, modified_ms)` for each file in `bin/`.
- On launch, each file is checked. If anything mismatches, Conductor
  emits `binary_verification_failed` and copies the file from
  `/Applications/Conductor.app/Contents/Resources/bin/`, then updates
  the manifest.
- We observed the recovery path in the binary: strings like
  `attempting copy from app bundle` and `binary_verification_recovered`.

**We tried**:

1. Replace `conductor-runtime` with our 4MB Go proxy. Conductor saw the
   size mismatch (4MB vs 62720272 bytes), re-extracted from bundle.
2. Patch the manifest first to claim 4MB as expected. Conductor's
   verification cross-references the bundle, saw mismatch, reverted the
   manifest AND re-extracted the binary.
3. ✅ **Replace the wrapper script `bin/sidecar` (103 bytes)** with a
   103-byte script that calls our proxy instead. Set mtime to match the
   manifest's expected value. The bundle doesn't need to know about us.
   `conductor-runtime` stays untouched (and code-signed with TeamID
   27XN666UJ7 — better not to touch it).

The wrapper script is what Conductor's Tauri shell actually invokes. We
confirmed via the strings `bin/sidecar` and `$APPDATA/bin/sidecar` in
the Rust binary. The wrapper's only job was `exec
"$DIR/conductor-runtime" "sidecar" "$@"`. We replace that with `exec
$REPO/bin/hohoho-proxy sidecar "$@"`, and the
proxy spawns the real `conductor-runtime sidecar` as its child.

## How the proxy works

```
Conductor (Tauri shell)
   │ launches via 103-byte sidecar wrapper script
   ▼
hohoho-proxy (our Go binary)
   │ spawns
   ▼
conductor-runtime sidecar (the real, signed Bun binary)
   │ listens on conductor-sidecar-v2-<sidecar_pid>.sock
   │
   │ ◄──── single persistent connection (this IS the rpcTunnel forever)
   │
hohoho-proxy
   │ listens on:
   │   conductor-sidecar-v2-<proxy_pid>.sock  (Conductor expects this)
   │   /tmp/hohoho-harness.sock               (our external clients)
   ▼
GUI (Conductor's Tauri shell)  +  harness clients (mmb-conductor, scripts)
```

The proxy multiplexes all client traffic through that single sidecar
connection. When a client sends a JSON-RPC request, the proxy:

1. Allocates a unique proxy-id (starts at 1,000,000 to avoid collisions
   with the real sidecar's own ids).
2. Stores `proxy-id → (client, original-id)`.
3. Rewrites the message's `id` and forwards to the real sidecar.

When the real sidecar replies:

1. Looks up `proxy-id` in the map.
2. Restores the original id (using `json.RawMessage` to preserve type —
   numeric or string).
3. Sends the reply to the right client only.

When the real sidecar emits a notification (no `id`):

- Broadcasts to **all** connected clients. Each client filters by
  `sessionId` on its own.

When the real sidecar makes an outbound request (e.g.,
`askUserQuestion`, `toolApproval`):

- Forwards to the **GUI primary** specifically — those need a human
  answer. If no GUI is connected, replies with an error.
- The GUI's response gets forwarded back to the real sidecar.

## What we built

| File                                       | What it does                          |
| ------------------------------------------ | ------------------------------------- |
| `cmd/hohoho-proxy/main.go`                 | The proxy daemon                      |
| `cmd/hohoho/main.go`                       | The harness CLI                       |
| `install.sh`                               | Replace wrapper, back up original     |
| `uninstall.sh`                             | Restore wrapper from backup           |
| `bin/hohoho-proxy`                         | Built proxy binary                    |
| `bin/hohoho`                               | Built CLI binary                      |
| `backups/sidecar.original`                 | Pristine wrapper script for restore   |

Current CLI commands:

```
hohoho list                       — list workspaces + sessions + statuses
hohoho send <workspace> "<text>"  — send a message to active session
hohoho busy                       — show workspaces mid-turn
hohoho watch <workspace>          — tail JSONL transcript
```

Verified end-to-end on 2026-05-03: sent a message to the `stuttgart`
workspace through the harness, got the agent's PONG reply in the GUI,
GUI tunnel never broke.

## Things we still don't fully know

- **`bin/sidecar-v2.bundled.js`** is the readable source for the sidecar
  protocol. Method handlers, schemas, and outgoing-request shapes are
  all in there. Worth re-reading when we want to extend the harness.
- **`bin/internal.bundled.js`** is the conductor-runtime "internal"
  subcommand — it talks to Roundhouse (the cloud backend). Less
  relevant for local-machine harness work.
- **Behavior on Conductor self-update.** Our wrapper has the right
  size+mtime today. If a future Conductor release changes the wrapper's
  expected size, our install will refuse (the size check guards
  unknown-content overwrites). Adapting will require updating the
  expected-size constant in `install.sh`.

## Workspace creation — what we figured out

We CAN create workspaces fully programmatically. `hohoho new` does:

1. `git worktree add -b <gh-user>/<name> $HOME/conductor/workspaces/<repo>/<name> main`
2. Insert a row into `workspaces` (state='ready')
3. Insert a row into `sessions` (status='idle', agent_type='claude')
4. Update `workspaces.active_session_id` to link them

The new workspace is visible to the harness immediately (`hohoho list`,
`hohoho send` work).

**The catch**: the Conductor GUI doesn't auto-refresh its workspace
sidebar. We extracted the frontend (it's React + a custom zustand-style
store called `workspaceService`), found the `refreshWorkspaces()`
method that the GUI itself uses, and confirmed by calling it manually
in the WebView console: the new workspace appears instantly. But there
is no Tauri event or notification we can fire from outside that
triggers `refreshWorkspaces()`. The frontend only calls it from three
places: app startup, `changeRootPath` mutation, and the incomplete-
workspace cleanup. Nothing reachable.

## Bundle patch attempt — blocked by macOS App Management TCC

The clean way to get a refresh is to inject a tiny bootstrap into the
WebView that polls `workspaceService.refreshWorkspaces()` every few
seconds. Tauri's WebView init scripts are baked into the Rust binary
as a `&'static str`. We found one (the devtools hotkey, 722 bytes at
offset 32926979 in `__TEXT`) and built a same-size replacement that
walks the React fiber tree to find `workspaceService`, stashes it on
`window.__hohohoWS`, and polls every 2s.

`patch-bundle.py` is the patcher. It does atomic backup and replace.
Running it failed with `PermissionError: [Errno 1] Operation not
permitted` when trying to write to `/Applications/Conductor.app/...`.

We tried sudo. **Sudo did not help.** macOS's **App Management TCC**
operates at a layer above root — even root processes are denied write
access to signed apps in `/Applications` unless the calling app has
been granted the `kTCCServiceSystemPolicyAppBundles` permission via
**System Settings → Privacy & Security → App Management**.

**To unblock**: user grants the terminal (Terminal.app / iTerm2 /
Warp / whatever they use) "App Management" permission, then re-runs
`sudo patch-bundle.py install`.

Open question: even with the patch in place, will macOS's hardened
runtime refuse to launch the modified binary because the page hashes
no longer match the embedded signature? Untested. The hash check
happens lazily as pages fault in. Our init script lives in `__TEXT`
as static data; the kernel may or may not validate that page when
Tauri reads it for injection. Empirical test: patch, attempt launch,
revert if it fails. **Did not get to this test** — App Management
permission was not granted yet.

## Lessons that would have saved time

1. **Singleton state in event-driven daemons is a foot-gun.** The
   `rpcTunnel` field assumes one client. Any multi-client work in this
   space needs to be aware.
2. **Code signing + binary verification are real constraints.** Don't
   replace signed binaries directly — find the smallest unsigned
   injection point (here: the wrapper script).
3. **Manifest-based verification is bypassable when the manifest is
   user-writable AND not cross-checked against the bundle.** Conductor
   does cross-check. So patching the manifest alone fails.
4. **A single-connection multiplexing proxy is the right pattern** for
   any "let multiple clients share a singleton-state IPC server"
   situation. JSON-RPC's id field gives you the routing primitive for
   free.
5. **macOS App Management TCC is not bypassable by sudo.** It's
   enforced at TCC layer, above the kernel's UID checks. Any tool that
   modifies signed apps in `/Applications` needs the user to grant
   App Management permission to the calling app first. Sudo password
   is necessary but not sufficient.
6. **lldb cannot attach to hardened-runtime apps without
   `com.apple.security.get-task-allow`.** No TCC prompt, no SIP
   bypass — kernel-level refusal. Re-signing with the entitlement is
   the only way, which means re-signing the whole app.
7. **Conductor's frontend uses two separate event channels**: Tauri
   events (`tauri://focus`, `store://change`, …) and JSON-RPC
   notifications via the sidecar UDS. Our proxy controls only the
   second. To trigger a Tauri event from outside, you'd need WebView
   IPC injection — which we couldn't get to.

## Conventions

- The proxy log lives at `/tmp/hohoho-proxy.log`. It's append-only and
  not rotated. Truncate it manually if it grows.
- The harness UDS lives at `/tmp/hohoho-harness.sock` (mode 0600).
- All binaries use Go modules; build with
  `go build -o bin/<name> ./cmd/<name>`.
- Code-signing: the proxy is unsigned. macOS doesn't enforce signature
  for child processes spawned via `exec`, so this works. If we ever
  ship this to other people, we'd need to deal with Gatekeeper.

## Lessons that would have saved time

1. **Singleton state in event-driven daemons is a foot-gun.** The
   `rpcTunnel` field assumes one client. Any multi-client work in this
   space needs to be aware.
2. **Code signing + binary verification are real constraints.** Don't
   replace signed binaries directly — find the smallest unsigned
   injection point (here: the wrapper script).
3. **Manifest-based verification is bypassable when the manifest is
   user-writable AND not cross-checked against the bundle.** Conductor
   does cross-check. So patching the manifest alone fails.
4. **A single-connection multiplexing proxy is the right pattern** for
   any "let multiple clients share a singleton-state IPC server"
   situation. JSON-RPC's id field gives you the routing primitive for
   free.
