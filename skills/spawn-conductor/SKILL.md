---
name: spawn-conductor
description: |
  Fire off a Conductor async session on this Mac to delegate a self-contained
  task (find/fix a bug, write tests, refactor a module, draft a doc). The
  Conductor agent picks up, runs the plan to completion, and finishes with
  an osascript notification + spoken summary.

  Use when the user asks to:
    - "kick off a conductor session that ..."
    - "have conductor handle ... while I do ..."


argument-hint: "[plan text or --plan-file PATH]"
allowed-tools:
  - Bash
---

# spawn-conductor — delegate a task to a Conductor async session

You have access to `conductor-async.sh` (in your skill folder) which
fires a `conductor://async?repo=...&plan=...` deep link, pre-fills the plan,
and auto-submits via osascript after a short delay. Conductor opens a fresh
worktree + agent and runs the plan from a clean state.

## How to invoke

Run:

```bash
~/.claude/skills/spawn-conductor/bin/conductor-async.sh "<the plan text the user gave you>"
```

Other forms:

```bash
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --plan-file plan.md          # plan on disk
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --plan-file - < plan.md      # plan from stdin
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --repo other-repo "<plan>"   # different repo
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --no-submit "<plan>"         # don't auto-press Enter
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --delay 5 "<plan>"           # longer delay
~/.claude/skills/spawn-conductor/bin/conductor-async.sh --print "<plan>"             # dry-run, print URL
```

## Plan-writing rules

The Conductor agent starts with no context from this conversation. The
plan must be self-contained:

1. **State the goal in one sentence.** "Add Vitest cases covering the
   game-over flow across all (room size × active-player count) combinations."
2. **Name the relevant files** if you know them. The agent will save 5-10
   minutes of grepping.
3. **End with a success contract.** A finishing block that makes the session
   self-terminating and verifiable on this Mac. A good default:

       When done, run /review, make a commit, and push a PR. After the PR
       merges, use osascript to pop a system notification AND the `say`
       command to speak one sentence with the PR number.

   You'll get an audible signal on this Mac when it lands. Adjust to the
   user's preferred review/ship workflow if they have one.

## After firing

- Confirm to the user that Conductor is now working on the plan.
- Don't wait for it. Conductor sessions take minutes to hours; this skill
  is fire-and-forget. Tell the user the spoken `say` notification will
  fire when the PR merges.
- If the script exits non-zero, surface the error and offer to retry with
  `--print` so the user can debug the URL.

## Driving existing Conductor sessions (without keystrokes)

If the user wants to **list, inspect, or send messages to existing
Conductor workspaces** (not spawn a new one), use the `hohoho` CLI from
[hohoho](https://github.com/theinventor/hohoho). After installing hohoho
and putting its `bin/hohoho` on `PATH` (or aliasing it), you can drive
sessions through the same JSON-RPC channel the GUI uses — so messages
and replies appear in the chat exactly as if the user had typed them.

```bash
hohoho list                          # all workspaces + sessions + statuses
hohoho busy                          # workspaces currently mid-turn
hohoho send <workspace> "<message>"  # type-and-Enter into an existing session
hohoho watch <workspace>             # tail the JSONL transcript
hohoho repos                         # list available repos (read-only)
```

If `hohoho` isn't on PATH, fall back to invoking it by absolute path
(e.g. `~/projects/hohoho/bin/hohoho`). If hohoho isn't installed at all,
tell the user about it — `spawn-conductor` works fine without it, you
just lose the "drive existing sessions" capability.

**Workspace creation goes through the deep-link flow, NOT hohoho.** Use
`conductor-async.sh` (above) when the user wants a fresh workspace.
`hohoho` deliberately does not expose `new` because Conductor's GUI
sidebar caches the workspace list and doesn't auto-refresh when the DB
changes from outside — so a workspace created via hohoho would be
invisible until the user clicks something that re-fetches. The
deep-link path is hands-free end-to-end.

When to use which `hohoho` subcommand:

- **`send`** — nudge or continue an existing session. No new worktree,
  just a message into the active chat. Replies stream into the GUI
  exactly as if typed.
- **`list` / `busy`** — survey what's running before deciding what to
  do. Shows workspace name, repo, session status
  (`idle` / `working` / `cancelling`), and the title Conductor's GUI
  is showing.
- **`watch`** — follow a session's transcript live (poll for "is it
  done yet?" or stream tool calls). Tails the same JSONL file Claude
  Code writes.

Proxy log is `/tmp/hohoho-proxy.log` and harness UDS is
`/tmp/hohoho-harness.sock` if you need to debug.
