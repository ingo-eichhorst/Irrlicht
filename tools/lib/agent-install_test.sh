#!/usr/bin/env bash
# agent-install_test.sh — unit tests for tools/onboarding-factory/scripts/lib/
# agent-install.sh and its CLI (#2230). Stub `npm` and `uv` sit first on PATH:
# they record their argv and lay down a fake binary that prints a configurable
# version line, so no network and no real install is involved. The live proof
# (a real npm install into a temporary root) is in the PR body; agent-install-
# mutations_test.sh breaks the version-equality check and the cleanup in turn.
#
# Run under /bin/bash 3.2 and Homebrew bash 5; each file asserts that the stubs
# actually ran where it claims they did (a log that stays empty fails the case).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/../.." && pwd)"
SCRIPTS="$ROOT/tools/onboarding-factory/scripts"
CLI="$SCRIPTS/agent-install.sh"
# shellcheck source=../onboarding-factory/scripts/lib/agent-install.sh
source "$SCRIPTS/lib/agent-install.sh"

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }
assert_eq() {
  if [[ "$3" == "$2" ]]; then pass "$1"; else fail "$1" "expected [$2] got [$3]"; fi
  return 0
}

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
STUBS="$TMP/stubs"; mkdir -p "$STUBS"
LOG="$TMP/installer.log"

# npm stub: `npm install --prefix P --no-audit --no-fund PKG@VER`. Lays down
# P/node_modules/.bin/$STUB_BIN printing $STUB_LINE (and, for opencode-v2's
# package.json read, P/node_modules/<pkg>/package.json at $STUB_PKGVER).
cat > "$STUBS/npm" <<'STUB'
#!/bin/sh
echo "npm $*" >> "$STUB_LOG"
[ "${STUB_FAIL:-}" = 1 ] && { echo "npm ERR! boom" >&2; exit 1; }
prefix=""; pkg=""
while [ $# -gt 0 ]; do
  case "$1" in --prefix) prefix="$2"; shift ;; install|--no-audit|--no-fund) ;; *) pkg="$1" ;; esac
  shift
done
name="${pkg%@*}"
mkdir -p "$prefix/node_modules/.bin" "$prefix/node_modules/$name"
if [ "${STUB_ABS:-}" = 1 ]; then
  # a postinstall-style binary that embeds its own install dir: dead once moved
  printf '#!/bin/sh\n[ -d "%s/node_modules" ] || exit 1\necho "%s"\n' "$prefix" "$STUB_LINE" > "$prefix/node_modules/.bin/$STUB_BIN"
else
  printf '#!/bin/sh\necho "exec $STUB_BIN" >> "%s"\necho "%s"\n' "$STUB_EXECLOG" "$STUB_LINE" > "$prefix/node_modules/.bin/$STUB_BIN"
fi
chmod +x "$prefix/node_modules/.bin/$STUB_BIN"
printf '{\n  "name": "%s",\n  "version": "%s"\n}\n' "$name" "${STUB_PKGVER:-0}" > "$prefix/node_modules/$name/package.json"
STUB
# uv stub: `uv tool install PKG==VER` with UV_TOOL_DIR / UV_TOOL_BIN_DIR exported.
cat > "$STUBS/uv" <<'STUB'
#!/bin/sh
echo "uv $* [UV_TOOL_DIR=$UV_TOOL_DIR UV_TOOL_BIN_DIR=$UV_TOOL_BIN_DIR]" >> "$STUB_LOG"
[ "${STUB_FAIL:-}" = 1 ] && exit 1
mkdir -p "$UV_TOOL_BIN_DIR" "$UV_TOOL_DIR"
printf '#!/bin/sh\necho "%s"\n' "$STUB_LINE" > "$UV_TOOL_BIN_DIR/$STUB_BIN"
chmod +x "$UV_TOOL_BIN_DIR/$STUB_BIN"
STUB
chmod +x "$STUBS/npm" "$STUBS/uv"
export STUB_LOG="$LOG" STUB_EXECLOG="$TMP/exec.log"
PATH="$STUBS:$PATH"

# run <root> <agent> <version> [stub env...]: the CLI, with stdout and stderr kept apart.
run() {
  local r="$1" a="$2" v="$3"; shift 3
  env "$@" bash "$CLI" "$a" "$v" --root "$r" >"$TMP/out" 2>"$TMP/err"
  return $?
}
fresh() { R="$TMP/root.$1"; rm -rf "$R"; mkdir -p "$R"; : > "$LOG"; : > "$STUB_EXECLOG"; }

echo "== npm: argv carries --prefix under the root, never -g =="
fresh 1
run "$R" pi 0.83.0 STUB_BIN=pi STUB_LINE=0.83.0; rc=$?
assert_eq "pi 0.83.0 installs" 0 "$rc"
assert_eq "stdout is the prefix's bin dir" "$R/pi/0.83.0/node_modules/.bin" "$(cat "$TMP/out")"
if [[ ! -s "$LOG" ]]; then
  fail "the npm stub ran" "its log is empty — the case proves nothing"
else
  argv="$(cat "$LOG")"
  if [[ "$argv" == *" --prefix $R/pi/0.83.0.tmp."* && "$argv" == *"@earendil-works/pi-coding-agent@0.83.0"* && "$argv" == *"--no-audit --no-fund"* ]]; then
    pass "argv: --prefix under the root, pinned @version, no audit/fund"
  else
    fail "argv shape" "got [$argv]"
  fi
  if [[ " $argv " == *" -g "* || " $argv " == *" --global "* || " $argv " == *" --location=global "* ]]; then
    fail "never -g" "argv was [$argv]"
  else
    pass "never -g"
  fi
fi
[[ -f "$R/pi/0.83.0/.complete" ]] && pass "the prefix is marked complete" || fail "complete marker" "absent"
assert_eq "no .tmp.* dir left" "" "$(find "$R" -name '*.tmp.*' | head -n1)"

echo "== a wrong reported version exits 2 and leaves nothing =="
fresh 2
run "$R" pi 0.83.0 STUB_BIN=pi STUB_LINE=0.99.0; rc=$?
assert_eq "exit 2" 2 "$rc"
[[ -s "$LOG" ]] && pass "the installer ran (the refusal is about its result)" || fail "the npm stub ran" "its log is empty"
assert_eq "no prefix and no .tmp.* behind" "" "$(find "$R" -mindepth 2 | head -n1)"
if grep -q "pi" "$TMP/err" && grep -q "0.83.0" "$TMP/err" && grep -q "0.99.0" "$TMP/err"; then
  pass "the message names the agent, the requested and the resolved version"
else
  fail "the message" "got [$(cat "$TMP/err")]"
fi

echo "== npm: the binary is verified where it is served, not where it was built =="
fresh 13
run "$R" pi 0.83.0 STUB_BIN=pi STUB_LINE=0.83.0 STUB_ABS=1; rc=$?
[[ -s "$LOG" ]] && pass "the npm stub ran" || fail "the npm stub ran" "its log is empty"
assert_eq "a binary that only works under the temp path exits 2" 2 "$rc"
assert_eq "no prefix and no .tmp.* behind" "" "$(find "$R" -mindepth 2 | head -n1)"

echo "== a failing installer exits 2 and leaves nothing =="
fresh 3
run "$R" codex 0.147.0 STUB_BIN=codex STUB_LINE="codex-cli 0.147.0" STUB_FAIL=1; rc=$?
assert_eq "exit 2" 2 "$rc"
[[ -s "$LOG" ]] && pass "the installer ran" || fail "the npm stub ran" "its log is empty"
assert_eq "nothing behind" "" "$(find "$R" -mindepth 2 | head -n1)"

echo "== a none agent exits 3 naming itself, and runs no installer =="
fresh 4
run "$R" muse 1.2.1; rc=$?
assert_eq "exit 3" 3 "$rc"
assert_eq "the reason names the agent" "no install recipe for muse (installed-only)" "$(cat "$TMP/err")"
assert_eq "no installer ran" "" "$(cat "$LOG")"
assert_eq "nothing on stdout" "" "$(cat "$TMP/out")"

echo "== a correct existing prefix is reused without calling the installer =="
fresh 5
run "$R" codex 0.147.0 STUB_BIN=codex STUB_LINE="codex-cli 0.147.0"; rc=$?
assert_eq "first install" 0 "$rc"
: > "$LOG"
run "$R" codex 0.147.0 STUB_BIN=codex STUB_LINE="codex-cli 0.147.0"; rc=$?
assert_eq "second call exits 0" 0 "$rc"
assert_eq "second call prints the bin dir" "$R/codex/0.147.0/node_modules/.bin" "$(cat "$TMP/out")"
assert_eq "the installer was not called again" "" "$(cat "$LOG")"

echo "== a mismatched existing prefix is refused, not overwritten =="
fresh 6
run "$R" codex 0.147.0 STUB_BIN=codex STUB_LINE="codex-cli 0.147.0"
: > "$LOG"
# the prefix now lies: its binary reports another version
printf '#!/bin/sh\necho "codex-cli 0.150.0"\n' > "$R/codex/0.147.0/node_modules/.bin/codex"
run "$R" codex 0.147.0 STUB_BIN=codex STUB_LINE="codex-cli 0.147.0"; rc=$?
assert_eq "exit 2" 2 "$rc"
assert_eq "the installer was not called" "" "$(cat "$LOG")"
if grep -q "0.150.0" "$TMP/err" && [[ "$(sed -n 2p "$R/codex/0.147.0/node_modules/.bin/codex")" == *0.150.0* ]]; then
  pass "the message names what it holds and the prefix is untouched"
else
  fail "refusal" "err [$(cat "$TMP/err")]"
fi

echo "== debris without the complete marker is cleared and reinstalled =="
fresh 7
mkdir -p "$R/pi/0.83.0/leftover"
run "$R" pi 0.83.0 STUB_BIN=pi STUB_LINE=0.83.0; rc=$?
assert_eq "exit 0" 0 "$rc"
[[ -e "$R/pi/0.83.0/leftover" ]] && fail "debris" "the leftover survived" || pass "the leftover is gone"

echo "== uv: tool dir and bin dir under the prefix =="
fresh 8
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.86.1"; rc=$?
assert_eq "aider installs" 0 "$rc"
assert_eq "stdout is <prefix>/bin" "$R/aider/0.86.1/bin" "$(cat "$TMP/out")"
if [[ ! -s "$LOG" ]]; then fail "the uv stub ran" "its log is empty"; else
  want="uv tool install aider-chat==0.86.1 [UV_TOOL_DIR=$R/aider/0.86.1/uv UV_TOOL_BIN_DIR=$R/aider/0.86.1/bin]"
  assert_eq "uv argv and env" "$want" "$(cat "$LOG")"
fi
fresh 9
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.1.0"; rc=$?
assert_eq "uv: a wrong version exits 2" 2 "$rc"
assert_eq "uv: nothing behind" "" "$(find "$R" -mindepth 2 | head -n1)"

echo "== uv: failing installer, reuse, refusal =="
fresh 12
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.86.1" STUB_FAIL=1; rc=$?
assert_eq "uv: a failing installer exits 2" 2 "$rc"
[[ -s "$LOG" ]] && pass "the uv stub ran" || fail "the uv stub ran" "its log is empty"
assert_eq "uv: nothing behind a failed install" "" "$(find "$R" -mindepth 2 | head -n1)"
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.86.1"; : > "$LOG"
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.86.1"; assert_eq "uv: reuse exits 0" 0 "$?"
assert_eq "uv: reuse calls no installer" "" "$(cat "$LOG")"
printf '#!/bin/sh\necho "aider 9.9.9"\n' > "$R/aider/0.86.1/bin/aider"
run "$R" aider 0.86.1 STUB_BIN=aider STUB_LINE="aider 0.86.1"; assert_eq "uv: a mismatched prefix is refused" 2 "$?"

echo "== opencode-v2: the 2.x binary is never executed =="
fresh 10
run "$R" opencode-v2 2.6.6 STUB_BIN=opencode2 STUB_LINE="opencode v9.9.9" STUB_PKGVER=2.6.6; rc=$?
assert_eq "installs on the package.json version" 0 "$rc"
[[ -s "$LOG" ]] && pass "the npm stub ran" || fail "the npm stub ran" "its log is empty"
assert_eq "no opencode2 binary ran" "" "$(cat "$STUB_EXECLOG")"

echo "== guards on the arguments =="
fresh 11
run "$R" pi --global STUB_BIN=pi; assert_eq "an option as a version: exit 1" 1 "$?"
run "$R" '../x' 1.0.0; assert_eq "a path as an agent: exit 1" 1 "$?"
run "$R" nonesuch 1.0.0; assert_eq "an unknown agent: exit 1" 1 "$?"
bash "$CLI" pi 0.83.0 --root relative/dir >/dev/null 2>&1; assert_eq "a relative root: exit 1" 1 "$?"
bash "$CLI" --env pi '../../x' --root "$R" >/dev/null 2>&1; assert_eq "--env refuses a path as a version" 1 "$?"
bash "$CLI" --env nonesuch 1.0.0 --root "$R" >/dev/null 2>&1; assert_eq "--env refuses an unknown agent" 1 "$?"
assert_eq "none of them ran an installer" "" "$(cat "$LOG")"

echo "== self-update lines: every agent prints something =="
for a in claudecode codex pi aider opencode opencode-v2 kiro-cli kiro-ide gemini-cli antigravity mistral-vibe mistral-vibe-v3 copilot hermes muse deepseek-harness junie; do
  out="$(agent_selfupdate_env "$a")"
  if [[ -z "$out" ]]; then fail "selfupdate $a" "printed nothing"; continue; fi
  bad="$(printf '%s\n' "$out" | grep -vE '^[A-Z][A-Z0-9_]*=[^ ]+$|^none known: ' | head -n1)"
  [[ -z "$bad" ]] && pass "selfupdate $a" || fail "selfupdate $a" "line [$bad] is neither KEY=VALUE nor 'none known: …'"
done
assert_eq "uv prefixes export UV_TOOL_DIR" "UV_TOOL_DIR=/r/hermes/0.19.0/uv" "$(agent_runtime_env hermes 0.19.0 /r | head -n1)"

echo "== the recipe's bin and field equal precheck.sh's arm =="
checked=0
for a in claudecode codex pi aider opencode kiro-cli kiro-ide gemini-cli antigravity mistral-vibe mistral-vibe-v3 copilot hermes muse deepseek-harness; do
  agent_install_recipe "$a" || { fail "recipe $a" "no arm"; continue; }
  [[ "$AI_KIND" == none ]] && continue
  arm="$(grep -E "^  $a\) +CLI_BIN=" "$SCRIPTS/precheck.sh" | head -n1)"
  want="CLI_BIN=\"$AI_BIN\"; VER_FIELD=$AI_FIELD"
  squashed="$(printf '%s' "$arm" | sed -E 's/^  [a-z0-9-]+\) +//; s/ *;;.*$//; s/ +;/;/; s/; +/; /')"
  assert_eq "recipe $a" "$want" "$squashed"
  checked=$((checked + 1))
done
[[ $checked -ge 10 ]] && pass "compared $checked arms" || fail "arms compared" "only $checked: the precheck scan has gone blind"

if [[ $fails -gt 0 ]]; then echo "agent-install_test: $fails FAILED"; exit 1; fi
echo "agent-install_test: ALL PASS"
