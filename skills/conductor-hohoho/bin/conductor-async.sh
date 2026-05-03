#!/usr/bin/env bash
# Fires a Conductor async session via the conductor:// deep link.
#
#   conductor://async?repo=<repo-name>&plan=<base64-plan>
#
# Conductor (macOS app) registers itself for that scheme; `open` hands the URL
# off to it. The base64 plan is URL-encoded because standard base64 contains
# +/= which collide with URL syntax.
#
# Usage:
#   scripts/conductor-async.sh "find and fix a bug, run /review, open PR"
#   scripts/conductor-async.sh --repo other-repo "your plan text"
#   scripts/conductor-async.sh --plan-file plan.md
#   scripts/conductor-async.sh --plan-file - < plan.md      # plan from stdin
#   scripts/conductor-async.sh --print "your plan"          # show URL, don't open

set -euo pipefail

repo=""
plan=""
plan_file=""
print_only=0
auto_submit=1
# 5s by default. Conductor needs time to: bring the app forward, create
# or focus the worktree session, render the chat input, and actually paste
# the plan into it. 2s was unreliable in practice; 5s lands consistently.
# Override with --delay if a particular machine needs more.
submit_delay=5

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo) repo="$2"; shift 2 ;;
    --plan-file) plan_file="$2"; shift 2 ;;
    --print) print_only=1; shift ;;
    --no-submit) auto_submit=0; shift ;;
    --delay) submit_delay="$2"; shift 2 ;;
    -h|--help)
      sed -n '2,16p' "$0" | sed 's/^# \?//'
      exit 0
      ;;
    --*) echo "unknown flag: $1" >&2; exit 1 ;;
    *)
      if [[ -z "$plan" ]]; then plan="$1"; shift
      else echo "extra positional arg: $1" >&2; exit 1
      fi
      ;;
  esac
done

if [[ -z "$repo" ]]; then
  repo=$(basename "$(git rev-parse --show-toplevel 2>/dev/null || pwd)")
fi

if [[ -n "$plan_file" ]]; then
  if [[ "$plan_file" == "-" ]]; then plan=$(cat); else plan=$(cat "$plan_file"); fi
fi

if [[ -z "$plan" ]]; then
  echo "no plan provided (positional arg, --plan-file PATH, or --plan-file -)" >&2
  exit 1
fi

# base64 encode the plan, then URL-encode the result so it survives the URL
# query string. Python is on every macOS, no extra deps needed.
plan_b64=$(printf '%s' "$plan" | base64 | tr -d '\n')
plan_enc=$(python3 -c 'import urllib.parse, sys; print(urllib.parse.quote(sys.argv[1], safe=""))' "$plan_b64")
repo_enc=$(python3 -c 'import urllib.parse, sys; print(urllib.parse.quote(sys.argv[1], safe=""))' "$repo")

url="conductor://async?repo=$repo_enc&plan=$plan_enc"

if (( print_only )); then
  echo "$url"
else
  echo "Opening Conductor session for repo=$repo"
  echo "Plan: $plan" | head -c 200
  printf '%s\n' "..."
  open "$url"
  if (( auto_submit )); then
    # The deep link pre-fills the chat box but doesn't send. Wait for
    # Conductor to focus + render the plan, then activate the window AND
    # send Return in the same osascript invocation so the keystroke can't
    # land in another app between the two steps. (Previous version sent the
    # keystroke to "process Conductor" without re-activating, and sometimes
    # the Enter dropped into whatever was actually frontmost.) First run
    # will prompt for Accessibility permission for the terminal that
    # launched the script — grant once and forget.
    echo "Auto-submitting in ${submit_delay}s (--no-submit to disable)…"
    sleep "$submit_delay"
    osascript <<'APPLESCRIPT' \
      || echo "auto-submit failed; press Enter manually in Conductor" >&2
tell application "Conductor" to activate
delay 0.15
tell application "System Events"
  tell process "Conductor"
    set frontmost to true
    keystroke return
  end tell
end tell
APPLESCRIPT
  fi
fi
