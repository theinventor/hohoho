---
name: conductor-hohoho
description: |
  Drive Conductor.app from Claude Code — both create new async workspaces
  and operate on existing ones. Use this skill for anything Conductor:

  Spawn a new workspace (fires conductor:// deep link + auto-submits):
    - "kick off a conductor session that ..."
    - "have conductor handle ... while I do ..."
    - "make a new conductor workspace for ..."
    - "spin up a worktree to ..."

  Drive existing workspaces (via the hohoho CLI proxy):
    - "list my conductor workspaces" / "what's running in conductor"
    - "what conductor sessions are busy?"
    - "send a message to the <workspace> session"
    - "tell conductor <workspace> to also handle ..."
    - "check on the <workspace> session" / "watch <workspace>"
    - "tail the transcript for <workspace>"


argument-hint: "[plan text, message, or hohoho subcommand]"
allowed-tools:
  - Bash
---

# conductor-hohoho — one skill for all Conductor operations

This skill is the single entrypoint for any Conductor.app task from
Claude Code. It routes based on what the user is asking for:

- **Create / spawn a new workspace** → use `conductor-async.sh` in this
  skill's `bin/` (fires the `conductor://async` deep link, auto-submits
  via osascript).
- **Operate on existing workspaces** (list, inspect, send a message,
  tail a transcript) → use the `hohoho` CLI from
  https://github.com/theinventor/hohoho.

If the user's intent is ambiguous, ask one clarifying question — but
default to "spawn new" only when they explicitly say "new", "spawn",
"kick off", or "make a workspace". Anything that references a workspace
that already exists, or a status check, is the hohoho path.

---

## Path A — Spawn a new workspace

Run:

```bash
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh "<the plan text the user gave you>"
```

Other forms:

```bash
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --plan-file plan.md          # plan on disk
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --plan-file - < plan.md      # plan from stdin
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --repo other-repo "<plan>"   # different repo
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --no-submit "<plan>"         # don't auto-press Enter
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --delay 5 "<plan>"           # longer delay
~/.claude/skills/conductor-hohoho/bin/conductor-async.sh --print "<plan>"             # dry-run, print URL
```

### Plan-writing rules

The Conductor agent starts with no context from this conversation. The
plan must be self-contained:

1. **State the goal in one sentence.** "Add Vitest cases covering the
   game-over flow across all (room size × active-player count) combinations."
2. **Name the relevant files** if you know them. The agent will save 5-10
   minutes of grepping.
3. **End with a success contract.** A finishing block that makes the
   session self-terminating and verifiable on this Mac. A good default:

       When done, run /review, make a commit, and push a PR. After the PR
       merges, use osascript to pop a system notification AND the `say`
       command to speak one sentence with the PR number.

   You'll get an audible signal on this Mac when it lands. Adjust to the
   user's preferred review/ship workflow if they have one.

### After firing

- Confirm to the user that Conductor is now working on the plan.
- Don't wait for it. Conductor sessions take minutes to hours; this path
  is fire-and-forget. Tell the user the spoken `say` notification will
  fire when the PR merges. Offer to `hohoho watch <workspace>` if they
  want to follow along (Path B).
- If the script exits non-zero, surface the error and offer to retry
  with `--print` so the user can debug the URL.

---

## Path B — Drive existing workspaces (hohoho)

Use the `hohoho` CLI. Prefer it on `PATH`; fall back to its repo path:

```bash
hohoho list                          # all workspaces + sessions + statuses
hohoho busy                          # workspaces currently mid-turn
hohoho send <workspace> "<message>"  # type-and-Enter into an existing session
hohoho watch <workspace>             # tail the JSONL transcript
hohoho repos                         # list available repos (read-only)
```

If `hohoho` isn't on PATH, fall back to invoking it by absolute path
(typical install: `~/projects/hohoho/bin/hohoho`). If hohoho isn't
installed at all, tell the user — Path A still works without it; they
just lose the "drive existing sessions" capability. Point them at the
repo: https://github.com/theinventor/hohoho.

### Subcommand picker

- **`send`** — nudge or continue an existing session. No new worktree,
  just a message into the active chat. Replies stream into the GUI
  exactly as if typed. Use when the user says "tell <workspace> to ..."
  or "have the <workspace> session also do ...".
- **`list`** — survey everything. Shows workspace name, repo, session
  status (`idle` / `working` / `cancelling`), and the title Conductor's
  GUI is showing. Use when the user asks what's running.
- **`busy`** — narrower version of `list` for "what's still working?"
- **`watch`** — follow a session's transcript live (poll for "is it
  done yet?" or stream tool calls). Tails the same JSONL file Claude
  Code writes. Use when the user asks to check on, follow, or tail a
  workspace.
- **`repos`** — read-only list of available repos. Use rarely — mostly
  when the user is about to spawn a workspace and doesn't remember the
  repo name (then chain into Path A with `--repo`).

### Workspace creation goes through Path A, NOT hohoho

`hohoho` deliberately does not expose `new` because Conductor's GUI
sidebar caches the workspace list and doesn't auto-refresh when the DB
changes from outside — so a workspace created via hohoho would be
invisible until the user clicks something that re-fetches. The
deep-link path is hands-free end-to-end. If the user asks for a new
workspace, always use Path A.

### Debugging hohoho

- Proxy log: `/tmp/hohoho-proxy.log`
- Harness UDS: `/tmp/hohoho-harness.sock`

If `hohoho list` fails or hangs, the proxy probably isn't running —
check that Conductor.app is open (the proxy is launched as Conductor's
sidecar wrapper) and that the user ran `install.sh` from the hohoho
repo.
