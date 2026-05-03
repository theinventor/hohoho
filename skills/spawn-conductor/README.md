# spawn-conductor (Claude Code skill)

A Claude Code skill that lets Claude delegate a self-contained task to a
fresh Conductor.app async session: it writes a plan, fires the
`conductor://async` deep link, auto-submits via osascript, and walks
away. The Conductor agent runs the plan in its own worktree and (if you
include the success contract from `SKILL.md`) speaks a notification on
this Mac when the PR lands.

Pairs with [hohoho](https://github.com/theinventor/hohoho) — that gives
Claude `list` / `send` / `watch` over **existing** Conductor sessions
(no keystroke automation, no GUI focus stealing). spawn-conductor
creates new workspaces; hohoho drives the ones already running.

## Install

```bash
mkdir -p ~/.claude/skills
cp -R skills/spawn-conductor ~/.claude/skills/spawn-conductor
chmod +x ~/.claude/skills/spawn-conductor/bin/conductor-async.sh
```

Then in any Claude Code session you can ask things like:

- "kick off a conductor session that adds vitest coverage for the
  game-over flow"
- "have conductor handle the dependency bump while I keep working on
  this branch"

Claude will pick up the skill, write a self-contained plan, and fire it.

## First run

The auto-submit uses osascript + System Events to press Return inside
Conductor's chat box. The first time you run it, macOS will prompt the
terminal that launched Claude Code (Terminal.app, iTerm, Conductor's
own terminal, etc.) for **Accessibility** permission. Grant once and
forget.

## Without hohoho

The skill still works — you just lose the "drive existing sessions"
section. spawn-conductor only needs the Conductor.app deep-link
handler, which Conductor registers on install.

## Files

```
spawn-conductor/
├── SKILL.md                  # what Claude reads
├── README.md                 # this file
└── bin/
    └── conductor-async.sh    # the deep-link + auto-submit script
```

## License

MIT — same as the parent repo.
