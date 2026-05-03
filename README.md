# hohoho (Harness of a Harness of a Harness, o)

Conductor mac app is a harness for coding agents, now you can harness it with this and manage it from a /remote-control claude code or open claw session!

A proxy + CLI for [Conductor.app](https://conductor.build) that lets you
**send messages into existing Conductor sessions from outside the GUI** —
without breaking the chat events the GUI itself relies on.

Status: macOS only, hobbyist tooling, works against Conductor 0.50.0 as of
2026-05-03. Run at your own risk; if a Conductor update changes internals
this may break.

## Pair this with the `conductor-hohoho` Claude Code skill

This repo also ships a Claude Code skill in [`skills/conductor-hohoho/`](skills/conductor-hohoho)
that you should install alongside the proxy. **One skill, both halves of
the workflow** — Claude routes between them based on what you ask:

- **"Kick off a new conductor session that ..."** → the skill writes a
  self-contained plan, fires the `conductor://async` deep link,
  auto-submits via osascript, and walks away. Conductor handles the
  rest in its own worktree.
- **"What's running in conductor?" / "Send a message to `<workspace>`"
  / "Watch `<workspace>`"** → the skill uses this `hohoho` CLI to talk
  to existing workspaces through the same JSON-RPC channel the GUI
  uses. No keystroke automation, no focus stealing, no GUI freeze.

Anything Conductor → that one skill.

### Why this combo is good

- **One Claude Code session can fan out to many.** Tell Claude "kick off
  three conductor sessions: one for the migration, one for the test
  backfill, one for the docs pass." The skill opens all three; you
  keep typing in your main session.
- **Nudge a stuck agent without leaving your editor.** "Tell the
  `monstermailbox` workspace the spec changed — also handle empty
  arrays." Behind the scenes that's `hohoho send` writing into the
  live chat as if you typed it. Replies stream back into Conductor's
  GUI.
- **Monitor without context-switching.** "Which conductor sessions are
  busy?" → `hohoho busy`. "Watch the auth workspace." → `hohoho watch
  auth`. No alt-tabbing.
- **Self-terminating sessions.** The skill's plan template ends with a
  success contract (`/review` → commit → PR → osascript notification +
  `say`). Spawn it, forget it, hear it land.
- **Survives full automation.** Both halves are unattended-safe: the
  deep link is hands-free, hohoho doesn't touch the keyboard at all.
  Drive everything from launchd, cron, another agent, whatever.

Install the skill with:

```bash
cp -R skills/conductor-hohoho ~/.claude/skills/conductor-hohoho
chmod +x ~/.claude/skills/conductor-hohoho/bin/conductor-async.sh
```

Then ask Claude things like *"kick off a conductor session that adds
vitest coverage for the game-over flow"*, *"what's running in
conductor?"*, or *"tell the auth-rewrite workspace the spec changed."*
See [`skills/conductor-hohoho/README.md`](skills/conductor-hohoho/README.md)
for details.

## Why

If you connect to Conductor's sidecar Unix socket directly to send a
`query` JSON-RPC, the sidecar overwrites a singleton `rpcTunnel` field
that the GUI uses for incoming events. Result: the GUI freezes (still
running, no events). See `WORKLOG.md` for the full story.

`hohoho` solves this with a **multiplexing proxy** that holds one
persistent connection to the real sidecar (so the rpcTunnel slot is
never touched by anyone else) and exposes a separate harness socket for
external scripts. The GUI keeps its event flow; we get a side channel
that can drive sessions like a normal user would.

## What you can do with it

```
hohoho list                            # all workspaces + sessions + statuses
hohoho busy                            # workspaces currently mid-turn
hohoho send <workspace> "<message>"    # type-and-Enter into an existing session
hohoho watch <workspace>               # tail the JSONL transcript
hohoho repos                           # list available repos (read-only)
```

`hohoho send` writes through the same JSON-RPC channel the GUI uses, so
your message and the agent's reply appear in the chat exactly as if you
had typed them in the Conductor window. You can drive sessions from a
launchd agent, a cron job, a script, an LLM agent, etc.

## What you CAN'T do (yet)

- **Create new workspaces.** The CLI has the code (`cmdNew` in
  `cmd/hohoho/main.go`) and it works at the SQLite + git-worktree level,
  but Conductor's GUI sidebar doesn't auto-refresh when the DB changes
  from outside. Until we crack that, use Conductor's own
  `conductor://async?repo=...&plan=...` deep link to create new
  workspaces. See `WORKLOG.md` for details on the bundle-patch attempt
  that was blocked by macOS App Management TCC.

## How it works

```
Conductor (Tauri Rust shell)
   │ launches via 103-byte sidecar wrapper script
   ▼
hohoho-proxy (this repo)
   │ spawns
   ▼
conductor-runtime sidecar (the real, signed Bun binary)
   │ listens on conductor-sidecar-v2-<sidecar_pid>.sock
   │ ◄── single persistent connection (this is the rpcTunnel forever)
   │
hohoho-proxy
   │ listens on:
   │   conductor-sidecar-v2-<proxy_pid>.sock  (Conductor expects this)
   │   /tmp/hohoho-harness.sock               (your scripts)
   ▼
GUI (Conductor's WebView)  +  harness clients (hohoho CLI, scripts)
```

The proxy multiplexes traffic over the single sidecar connection by
rewriting JSON-RPC `id` fields and routing responses back to the
right client. Notifications (no `id`) are broadcast to all clients;
sidecar-initiated requests (`askUserQuestion`, `toolApproval`, etc.)
are routed to the GUI specifically.

The install replaces Conductor's 103-byte `bin/sidecar` wrapper script
with a 103-byte (matching mtime) replacement that calls our proxy
instead. The signed `conductor-runtime` binary is **not** modified.
Conductor's binary verification machinery stays happy.

## Build

```
go build -o bin/hohoho-proxy ./cmd/hohoho-proxy
go build -o bin/hohoho ./cmd/hohoho
```

You need:
- macOS arm64 (untested on x86_64 Macs)
- Go 1.22+ (Go 1.26 is what I built with)
- Conductor.app installed at `/Applications/Conductor.app`

## Install

```
# Quit Conductor.app first (Cmd-Q), then:
./install.sh
# Relaunch Conductor.app
```

Verify by:
- `tail -f /tmp/hohoho-proxy.log` — startup lines
- `ls -la /tmp/hohoho-harness.sock` — should exist
- `./bin/hohoho list` — should show your workspaces
- The Conductor GUI should behave exactly as before (proxy is transparent)

The installer:
- Refuses to run while Conductor is alive
- Backs up the original wrapper to `backups/sidecar.original` (sha256
  recorded in metadata)
- Detects Conductor self-updates and re-backs-up if needed

## Uninstall

```
# Quit Conductor.app first.
./uninstall.sh
# Relaunch Conductor.
```

Restores the original wrapper from backup. Clean revert.

## Files

```
hohoho/
├── README.md
├── WORKLOG.md                     # the engineering story / why this exists
├── go.mod / go.sum
├── install.sh / uninstall.sh
├── patch-bundle.py                # experimental, currently blocked by App Management TCC
├── cmd/
│   ├── hohoho-proxy/main.go      # the proxy daemon
│   └── hohoho/main.go            # harness CLI
├── skills/
│   └── conductor-hohoho/          # Claude Code skill (install into ~/.claude/skills/)
├── bin/                           # built binaries (gitignored)
└── backups/                       # install-time backups (gitignored)
```

## License

MIT — see `LICENSE`.

## Disclaimer

Not affiliated with Conductor.build. This is hobbyist reverse-engineering
of public, on-disk binaries on my own machine. If the Conductor team would
prefer this not exist, ping me and we can talk. The intent is to enable
agent-driven workflows on top of a tool I love.
