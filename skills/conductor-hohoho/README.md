# conductor-hohoho (Claude Code skill)

A single Claude Code skill that drives **all** Conductor.app operations:

- **Spawn a new workspace.** Claude writes a self-contained plan, fires
  the `conductor://async` deep link, auto-submits via osascript, and
  walks away. The Conductor agent runs the plan in its own worktree and
  (if you include the success contract from `SKILL.md`) speaks a
  notification on this Mac when the PR lands.
- **Drive existing workspaces.** Through the `hohoho` CLI:
  `list` / `busy` / `send` / `watch` / `repos`. No keystroke
  automation, no GUI focus stealing — messages go through the same
  JSON-RPC channel Conductor's GUI uses.

The skill routes to the right path based on what you ask:

| You say | Skill does |
|---|---|
| "kick off a conductor session that ..." / "make a new workspace for ..." | fires `conductor-async.sh` (Path A) |
| "what's running in conductor?" / "list workspaces" | `hohoho list` (Path B) |
| "tell `<workspace>` to also handle ..." | `hohoho send <workspace> "..."` |
| "watch `<workspace>`" / "tail `<workspace>`" | `hohoho watch <workspace>` |

Anything Conductor → this skill.

## Install

```bash
mkdir -p ~/.claude/skills
cp -R skills/conductor-hohoho ~/.claude/skills/conductor-hohoho
chmod +x ~/.claude/skills/conductor-hohoho/bin/conductor-async.sh
```

For the existing-workspace half, you also need `hohoho` installed and
running — see https://github.com/theinventor/hohoho. Path A works
without it.

## First run

The auto-submit uses osascript + System Events to press Return inside
Conductor's chat box. The first time you run it, macOS will prompt the
terminal that launched Claude Code (Terminal.app, iTerm, Conductor's
own terminal, etc.) for **Accessibility** permission. Grant once and
forget.

## Files

```
conductor-hohoho/
├── SKILL.md                  # what Claude reads
├── README.md                 # this file
└── bin/
    └── conductor-async.sh    # the deep-link + auto-submit script
```

## License

MIT — same as the parent repo.
