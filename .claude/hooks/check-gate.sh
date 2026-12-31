#!/usr/bin/env bash
# Claude Code hooks for this checkout, wired up in .claude/settings.json.
#
#   check-gate.sh session-start   remember what the checkout looked like when the session started
#   check-gate.sh stop            before Claude ends its turn, run scripts/check.sh for what changed;
#                                 a failure sends Claude back to fix it, at most 3 rounds per turn
#
# Nothing runs when the session changed nothing here, or when this exact tree already passed.
# To turn the Stop checks off for yourself, set NIUDALI_STOP_CHECKS=0 in the "env" block of
# ~/.claude/settings.json or .claude/settings.local.json.
set -uo pipefail

event=${1:-}
input=$(cat 2>/dev/null || true)

repo=$(cd "$(dirname "$0")/../.." && pwd) || exit 0
cd "$repo" || exit 0
state=$(git rev-parse --path-format=absolute --git-path claude-check 2>/dev/null) || exit 0
mkdir -p "$state" || exit 0

field() {
  if command -v jq >/dev/null 2>&1; then
    printf '%s' "$input" | jq -r --arg k "$1" '.[$k] // empty' 2>/dev/null || true
  else
    printf '%s' "$input" | tr -d '\n' | sed -n "s/.*\"$1\"[[:space:]]*:[[:space:]]*\"\{0,1\}\([^\",}]*\).*/\1/p"
  fi
}
json_string() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g' | tr '\n\t' '  '; }

sid=$(field session_id | tr -d '\n' | tr -c 'A-Za-z0-9_-' '_')
sid=${sid:-unknown}

# Identifies the working tree: HEAD, tracked edits and untracked files (ignored files don't count).
fingerprint() {
  {
    git rev-parse HEAD
    git diff HEAD --no-ext-diff --no-color --binary
    git ls-files --others --exclude-standard
    git ls-files --others --exclude-standard -z | xargs -0 git hash-object --
  } 2>/dev/null | git hash-object --stdin
}

case "$event" in
  session-start)
    # SessionStart prints nothing: its stdout would be added to Claude's context.
    [ -f "$state/$sid.start" ] || fingerprint >"$state/$sid.start"
    find "$state" -type f -mtime +7 -exec rm -f {} + 2>/dev/null || true
    exit 0
    ;;
  stop) ;;
  *) exit 0 ;;
esac

[ "${NIUDALI_STOP_CHECKS:-1}" = 0 ] && exit 0
[ -f scripts/check.sh ] || exit 0

# A new turn gets a fresh budget of 3 rounds.
[ "$(field stop_hook_active)" = true ] || rm -f "$state/$sid.tries"

current=$(fingerprint)
if [ -f "$state/$sid.start" ] && [ "$(cat "$state/$sid.start")" = "$current" ]; then
  exit 0
fi
if [ -f "$state/last-pass" ] && [ "$(cat "$state/last-pass")" = "$current" ]; then
  exit 0
fi

log="$state/$sid.log"
bash scripts/check.sh >"$log" 2>&1 </dev/null
status=$?

if [ "$status" = 0 ]; then
  printf '%s\n' "$current" >"$state/last-pass"
  exit 0
fi
if [ "$status" = 3 ]; then
  tools=$(sed -n 's/.*missing tools: \([a-z ]*\).*/\1/p' "$log" | tail -n 1)
  printf '{"systemMessage": "scripts/check.sh could not verify this change: %s not installed. CI still runs those checks."}\n' \
    "$(json_string "${tools:-a tool is}")"
  exit 0
fi

tries=$(($(cat "$state/$sid.tries" 2>/dev/null || echo 0) + 1))
echo "$tries" >"$state/$sid.tries"
if [ "$tries" -gt 3 ]; then
  printf '{"systemMessage": "scripts/check.sh still fails after 3 rounds, so Claude was allowed to stop. Output: %s"}\n' \
    "$(json_string "$log")"
  exit 0
fi

{
  echo "scripts/check.sh failed (round $tries of 3). Fix what this change broke, run it again, then finish."
  tail -n 80 "$log" | tail -c 8000
  echo "If a failure is in code this session did not touch, or a check itself looks wrong, don't edit the check"
  echo "or work around it: stop and say what is blocking you."
} >&2
echo "Checks failed"
exit 2
