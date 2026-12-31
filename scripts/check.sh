#!/usr/bin/env bash
# scripts/check.sh: the checks a change has to pass, in one place.
#
#   scripts/check.sh           policy gates, then vet, build, lint and tests for what changed (default, fast)
#   scripts/check.sh --full    policy gates, then everything .github/workflows/ci.yml runs
#   scripts/check.sh --gates   policy gates only (.github/workflows/team-checks.yml runs this on every PR)
#   --base <ref>               compare with <ref> instead of origin/main
#
# "What changed" is everything that differs from the merge base with <ref>: commits on this branch,
# staged and unstaged edits, and new untracked files.
#
# The policy gates enforce the AGENTS.md rules that a tool can check. They look at added lines only,
# so existing code is not flagged until a change adds to the problem.
#
# Exit status: 0 passed; 1 a check failed; 3 nothing failed, but go or bun is missing, so part of the
# change was not verified; 64 usage error.
set -uo pipefail

usage() { sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'; }

mode=changed
base=${CHECK_BASE:-}
while [ $# -gt 0 ]; do
  case "$1" in
    --changed) mode=changed ;;
    --full) mode=full ;;
    --gates) mode=gates ;;
    --base)
      [ $# -ge 2 ] || { usage >&2; exit 64; }
      base=$2
      shift
      ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 64 ;;
  esac
  shift
done

g() { git -c core.quotePath=false "$@"; }

root=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "check.sh: run it inside the new-api checkout" >&2; exit 1; }
cd "$root" || exit 1

# Hooks and some editors start with a minimal PATH, so also look where go and bun are usually installed.
find_tool() {
  local name=$1 dir
  shift
  command -v "$name" >/dev/null 2>&1 && return 0
  for dir in "$@"; do
    if [ -x "$dir/$name" ]; then
      PATH="$dir:$PATH"
      return 0
    fi
  done
  return 1
}
find_tool go ${GOROOT:+"$GOROOT/bin"} /usr/local/go/bin /opt/homebrew/bin "$HOME"/sdk/go*/bin "$HOME"/.local/share/go*/go/bin || true
find_tool bun "$HOME/.bun/bin" /opt/homebrew/bin /usr/local/bin || true
export PATH

if [ -z "$base" ]; then
  for candidate in origin/main main; do
    if git rev-parse --verify -q "$candidate^{commit}" >/dev/null; then
      base=$candidate
      break
    fi
  done
fi
mb=$(git merge-base "$base" HEAD 2>/dev/null) || { echo "check.sh: no merge base with '$base' (fetch it, or pass --base)" >&2; exit 1; }

changed=$({ g diff --no-ext-diff --name-only --diff-filter=ACMR "$mb" --; g ls-files --others --exclude-standard; } | sort -u)
deleted=$(g diff --no-ext-diff --name-only --diff-filter=D "$mb" --)

failed=""
missing=""
fail() { failed="${failed}${1}"$'\n'; }
need() {
  command -v "$1" >/dev/null 2>&1 && return 0
  case " $missing " in *" $1 "*) ;; *) missing="${missing:+$missing }$1" ;; esac
  return 1
}
run() {
  local label=$1
  shift
  printf '\n== %s\n' "$label"
  "$@" || fail "$label"
}
in_dir() {
  local dir=$1
  shift
  (cd "$dir" && "$@")
}

# The root package embeds web/dist, which CI fills with an empty placeholder for Go checks. Do the
# same only when it is missing, and remove it afterwards so a later release build can't embed it.
placeholder=""
ensure_web_dist() {
  [ -e web/dist/index.html ] && return 0
  mkdir -p web/dist && : >web/dist/index.html && placeholder=web/dist/index.html
}
cleanup() {
  if [ -n "$placeholder" ]; then
    rm -f "$placeholder"
    rmdir web/dist 2>/dev/null || true
  fi
}
trap cleanup EXIT

# ---------------------------------------------------------------------------------------------
# Policy gates
# ---------------------------------------------------------------------------------------------

# Prints the added Go lines that match <pattern>, for each file where the change adds more matching
# lines than it removes: editing a line that already matched is not flagged, adding one is.
# Patterns are awk EREs without backslashes or slashes, so mawk, gawk and BSD awk agree on them.
new_go_matches() {
  local pattern=$1 skip_files=$2 skip_lines=$3
  {
    g diff --no-ext-diff -U0 --no-color --diff-filter=ACMR "$mb" -- '*.go' || exit 1
    g ls-files --others --exclude-standard -- '*.go' | while IFS= read -r f; do
      printf 'diff --git a/%s b/%s\n+++ b/%s\n@@ -0,0 +1 @@\n' "$f" "$f" "$f"
      sed 's/^/+/' "$f"
    done
  } | awk -v pat="$pattern" -v skipf="$skip_files" -v skipl="$skip_lines" '
    substr($0, 1, 11) == "diff --git " { header = 1; file = ""; next }
    header && substr($0, 1, 6) == "+++ b/" { file = substr($0, 7); next }
    substr($0, 1, 2) == "@@" { header = 0; next }
    header || file == "" || file ~ skipf { next }
    {
      sign = substr($0, 1, 1); line = substr($0, 2)
      if ((sign != "+" && sign != "-") || line !~ pat || line ~ skipl) next
      if (sign == "+") { added[file]++; hits[file] = hits[file] "  " file ": " line "\n" }
      else removed[file]++
    }
    END { for (f in added) if (added[f] > removed[f] + 0) printf "%s", hits[f] }'
}

gate_gofmt() {
  local files bad
  files=$(printf '%s\n' "$changed" | grep -E '\.go$' || true)
  [ -n "$files" ] || return 0
  need gofmt || { echo "gofmt not found, skipped"; return 0; }
  bad=$(printf '%s\n' "$files" | while IFS= read -r f; do [ -f "$f" ] && gofmt -l "$f"; done)
  [ -z "$bad" ] && return 0
  echo "Run gofmt -w on:"
  printf '%s\n' "$bad" | sed 's/^/  /'
  return 1
}

gate_json() {
  local hits
  hits=$(new_go_matches \
    '(^|[^A-Za-z0-9_])json[.](Marshal|MarshalIndent|Unmarshal|NewDecoder|NewEncoder)[(]' \
    '_test[.]go$|^common/json[.]go$|^relaykit/relayconvert/kitutil/json[.]go$|^pluginkit/json[.]go$|^tokenkit/' \
    'check:allow-json') || { echo "the gate itself failed to run"; return 1; }
  [ -z "$hits" ] && return 0
  echo "New direct encoding/json calls. Use common.Marshal, common.Unmarshal, common.DecodeJson and friends"
  echo "(kitutil.* inside relaykit, the pluginkit/json.go helpers inside pluginkit); see AGENTS.md, JSON package."
  echo "A codec implementation can mark its line with // check:allow-json."
  printf '%s\n' "$hits" | head -n 20
  return 1
}

gate_lock() {
  local hits
  hits=$(new_go_matches \
    'gorm:query_option|clause[.]Locking[{][^}]*(Strength:[ ]*"UPDATE"|LockingStrengthUpdate)' \
    '_test[.]go$|^model/locking[.]go$' \
    'check:allow-lock') || { echo "the gate itself failed to run"; return 1; }
  [ -z "$hits" ] && return 0
  echo "Take SELECT ... FOR UPDATE row locks with lockForUpdate(tx) from model/locking.go;"
  echo "see AGENTS.md, Database compatibility."
  printf '%s\n' "$hits" | head -n 20
  return 1
}

# Lines naming the protected project identity may be added, never removed (AGENTS.md, Protected
# project information). Only files whose job is to carry that identity are counted; Go code naming the
# module path in imports changes for ordinary reasons.
gate_identity() {
  local f before after bad=""
  for f in LICENSE NOTICE README.md README.en.md README.fr.md README.ja.md README.zh_CN.md README.zh_TW.md go.mod web/index.html; do
    if printf '%s\n' "$deleted" | grep -qxF "$f"; then
      bad="$bad $f(deleted)"
      continue
    fi
    printf '%s\n' "$changed" | grep -qxF "$f" || continue
    before=$(git show "$mb:$f" 2>/dev/null | grep -ciE 'new-api|quantumnous' || true)
    after=$(grep -ciE 'new-api|quantumnous' "$f" 2>/dev/null || true)
    if [ "${after:-0}" -lt "${before:-0}" ]; then
      bad="$bad $f(${before:-0}->${after:-0} lines)"
    fi
  done
  [ -z "$bad" ] && return 0
  echo "References to the protected project identity (new-api, QuantumNous) were removed from:$bad"
  echo "See AGENTS.md, Protected project information."
  return 1
}

gate_secrets() {
  local names keys
  names=$(printf '%s\n' "$changed" \
    | grep -E '(^|/)(\.env(\.[^/]+)?|local\.env(\.[^/]+)?|[^/]+\.(pem|p12|pfx|db|sqlite|sqlite3)|id_(rsa|ecdsa|ed25519))$' \
    | grep -vE '(^|/)\.env(\.[^/]+)?\.example$|(^|/)testdata/' || true)
  keys=$(printf '%s\n' "$changed" | grep -vE '_test\.go$|(^|/)testdata/' | while IFS= read -r f; do
    [ -f "$f" ] && grep -lE -- '-----BEGIN ([A-Z]+ )?PRIVATE KEY-----' "$f" 2>/dev/null
  done || true)
  [ -z "$names$keys" ] && return 0
  echo "Keys, real env files and database files must never be committed (AGENTS.md, Team Git and Production Workflow):"
  printf '%s\n' "$names" "$keys" | grep . | sort -u | sed 's/^/  /'
  return 1
}

run_gates() {
  run "gate: gofmt on changed Go files" gate_gofmt
  run "gate: no new direct encoding/json calls" gate_json
  run "gate: row locks through lockForUpdate" gate_lock
  run "gate: protected project identity kept" gate_identity
  run "gate: no keys, env files or databases" gate_secrets
}

# ---------------------------------------------------------------------------------------------
# Checks for what changed
# ---------------------------------------------------------------------------------------------

go_module_of() {
  case "$1" in
    relaykit/*) echo relaykit ;;
    tokenkit/*) echo tokenkit ;;
    pluginkit/*) echo pluginkit ;;
    web/* | electron/* | docs/* | ops/* | deploy/* | bin/* | assets/* | scripts/* | .github/* | .claude/* | .agents/*) echo - ;;
    *) echo . ;;
  esac
}

# The nearest directory at or above the file that holds Go files: the package to vet and test.
go_package_of() {
  local dir
  dir=$(dirname "$1")
  while :; do
    if ls "$dir"/*.go >/dev/null 2>&1; then
      echo "$dir"
      return 0
    fi
    [ "$dir" = . ] && return 1
    dir=$(dirname "$dir")
  done
}

check_go_changed() {
  local f mod pkg rel modules="" lines="" m pkgs whole
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    mod=$(go_module_of "$f")
    [ "$mod" = - ] && continue
    case "$f" in
      go.mod | go.sum | */go.mod | */go.sum) lines="$lines$mod ALL"$'\n' ;;
      *)
        pkg=$(go_package_of "$f") || continue
        # A file that isn't Go counts only inside a package directory, where tests or //go:embed may
        # read it. Top-level files like README.md or the makefile don't touch Go code.
        case "$f" in *.go) ;; *) [ "$pkg" = . ] && continue ;; esac
        if [ "$mod" = . ]; then rel="./$pkg"; else rel=".${pkg#"$mod"}"; fi
        [ "$rel" = "./." ] && rel=.
        lines="$lines$mod $rel"$'\n'
        ;;
    esac
    case " $modules " in *" $mod "*) ;; *) modules="$modules $mod" ;; esac
  done <<EOF
$changed
$deleted
EOF
  [ -n "$modules" ] || return 0
  need go || return 0

  # The root module imports the other three through replace directives, so it builds whenever any changes.
  case " $modules " in *" . "*) ;; *) modules=". $modules" ;; esac
  ensure_web_dist
  for m in $modules; do
    whole=$(printf '%s' "$lines" | grep -qxF "$m ALL" && echo yes || true)
    pkgs=$(printf '%s' "$lines" | awk -v m="$m" '$1 == m && $2 != "ALL" { print $2 }' | sort -u | tr '\n' ' ')
    run "go build ./... ($m)" in_dir "$m" env GOWORK=off go build ./...
    if [ -n "$whole" ]; then
      run "go vet ./... ($m)" in_dir "$m" env GOWORK=off go vet ./...
      if [ "$m" = . ]; then
        run "make test (all Go modules)" env GOWORK=off make test
      else
        run "go test ./... ($m)" in_dir "$m" env GOWORK=off go test ./...
      fi
    elif [ -n "${pkgs// /}" ]; then
      run "go vet ${pkgs% } ($m)" in_dir "$m" env GOWORK=off go vet $pkgs
      # make test leaves out the root main package, which needs a real web/dist; so does this.
      pkgs=$(printf '%s\n' $pkgs | grep -vxF . | tr '\n' ' ' || true)
      if [ -n "${pkgs// /}" ]; then
        run "go test ${pkgs% } ($m)" in_dir "$m" env GOWORK=off go test $pkgs
      fi
    fi
  done
}

check_web_changed() {
  local web_files lint_files
  web_files=$(printf '%s\n' "$changed" | grep -E '^web/' || true)
  if [ -n "$web_files" ] && need bun; then
    if [ ! -d web/node_modules ] || printf '%s\n' "$changed" | grep -qE '^web/(package\.json|bun\.lockb?)$'; then
      run "bun install --frozen-lockfile (web)" in_dir web bun install --frozen-lockfile
    fi
    run "typecheck (web)" in_dir web bun check -b
    # web/AGENTS.md: lint every touched file and leave no errors.
    lint_files=$(printf '%s\n' "$web_files" | grep -E '\.(ts|tsx|js|jsx|mjs|cjs)$' | sed 's|^web/||' \
      | while IFS= read -r f; do [ -f "web/$f" ] && echo "$f"; done || true)
    if [ -n "$lint_files" ]; then
      run "oxlint changed files (web)" in_dir web ./node_modules/.bin/oxlint -c .oxlintrc.json $lint_files
    fi
    run "tests related to the change (web)" in_dir web bun run test --changed "$mb"
  fi
  if printf '%s\n' "$changed" | grep -qE '^plugins/.*\.(js|mjs|ts)$' && need bun; then
    [ -d web/node_modules ] || run "bun install --frozen-lockfile (web)" in_dir web bun install --frozen-lockfile
    run "oxlint task plugins" in_dir web bun run lint:plugins
  fi
}

# The same steps as .github/workflows/ci.yml.
check_full() {
  local m
  if need go; then
    ensure_web_dist
    for m in . relaykit tokenkit pluginkit; do run "go vet ./... ($m)" in_dir "$m" env GOWORK=off go vet ./...; done
    for m in . relaykit tokenkit pluginkit; do run "go build ./... ($m)" in_dir "$m" env GOWORK=off go build ./...; done
    run "make test (all Go modules)" env GOWORK=off make test
  fi
  if need bun; then
    run "bun install --frozen-lockfile (web)" in_dir web bun install --frozen-lockfile
    run "typecheck (web)" in_dir web bun check -b
    run "tests (web)" in_dir web bun run test
  fi
}

# ---------------------------------------------------------------------------------------------

count=$(printf '%s\n' "$changed" "$deleted" | grep -c . || true)
echo "check.sh $mode: base $base ($(git rev-parse --short "$mb")), $count changed files"
start=$SECONDS

run_gates
case "$mode" in
  changed)
    check_go_changed
    check_web_changed
    ;;
  full) check_full ;;
esac

echo
elapsed=$((SECONDS - start))
if [ -n "$failed" ]; then
  echo "FAILED after ${elapsed}s:"
  printf '%s' "$failed" | sed 's/^/  - /'
  [ -z "$missing" ] || echo "Not run, missing tools: $missing"
  exit 1
fi
if [ -n "$missing" ]; then
  echo "NOT VERIFIED after ${elapsed}s: missing tools: $missing. Install them, or leave these checks to CI."
  exit 3
fi
echo "ALL CHECKS PASSED after ${elapsed}s ($mode)"
exit 0
