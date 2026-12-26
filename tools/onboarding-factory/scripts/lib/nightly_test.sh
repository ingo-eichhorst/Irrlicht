#!/usr/bin/env bash
# nightly_test.sh — drives scripts/nightly.sh (#2231) end to end under stubs, and
# grades the night it records with the REAL `of nightly grade|control|report`.
#
# What is stubbed, and what is not. Stubbed: run-cell.sh (NIGHTLY_RUN_CELL: a
# live cell costs a paid model turn), the agent preflight lib from #2234
# (NIGHTLY_AGENT_PREFLIGHT_LIB; this phase codes against its fixed contract),
# the agent CLIs on PATH, agent-install.sh (NIGHTLY_AGENT_INSTALL: a real install
# downloads a package), and the `of` verbs that read a staged run or the
# network (`record check`, `shape`, `release latest`, `nightly select`,
# `status`). Not stubbed: nightly.sh itself, precheck.sh's version table,
# lib/cli-version.sh, and `of nightly grade|control|report`, built from this
# checkout, so a retry decision, a control decision and a verdict here are the
# shipped judge's.
#
# The install stub writes a fake CLI that prints the version it was asked for,
# and the run-cell stub stamps the version it resolves from its own PATH, so a
# version asserted below travelled the real path: prefix, PATH, run.
#
# Cases: preflight not_run gives NOT RUN and never calls run-cell; red then green
# calls run-cell exactly twice; red twice stops at two; --shared-host skips
# claudecode; a missing preflight lib exits 2; a dirty replaydata/agents refuses;
# a pre-staging rc is NOT RUN; the coexist env reaches run-cell; --dry-run
# writes nothing; a moved ref or touched replaydata/ turns the night red; a hung
# cell is stopped at the timeout. The --versions latest cases are at the end, the
# ones about an agent's home of its own (N3) last.
#
# Usage: nightly_test.sh [installed|latest|homes]. No argument runs all; one part
# is for the mutation suites, which judge each driver row by one of them.
#
# Bash 3.2 compatible (the test and the script it drives).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

PART="${1:-all}"
case "$PART" in all | installed | latest | homes) ;; *) echo "  FAIL: unknown part '$PART'" >&2; exit 1 ;; esac

DIR="$(cd "$(dirname "$0")" && pwd)"
NIGHTLY="$DIR/../nightly.sh"
REPO="$(cd "$DIR/../../../.." && pwd)"
SESSION_VERSIONS="$REPO/replaydata/agents/codex/session-versions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/nightly-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() { [[ "$3" == "$2" ]] && pass "$1" || fail "$1" "$2" "$3"; return 0; }
assert_contains() { [[ "$3" == *"$2"* ]] && pass "$1" || fail "$1" "*$2*" "$3"; return 0; }

command -v jq >/dev/null 2>&1 || { echo "  FAIL: jq not found" >&2; exit 1; }
command -v go >/dev/null 2>&1 || { echo "  FAIL: go not found: this test builds \`of\` from the checkout" >&2; exit 1; }

# NIGHTLY_TEST_REAL_OF reuses a binary the caller built from this same checkout
# (tools/lib/nightly-mutations_test.sh builds one for all its rows); unset, the
# test builds its own.
REAL_OF="${NIGHTLY_TEST_REAL_OF:-$TMP/real-of}"
if [[ ! -x "$REAL_OF" ]] && ! (cd "$REPO" && go build -o "$REAL_OF" ./tools/onboarding-factory/cmd/of) 2>"$TMP/build.err"; then
  echo "  FAIL: could not build of: $(cat "$TMP/build.err")" >&2
  exit 1
fi

# From here on HOME is a made-up folder with made-up logins: a latest night links
# the login of codex and pi into a home of its own, and no test may reach a real
# one. (Go, above, needed the real HOME for its build cache.)
FAKE_HOME="${TMP:?}/home"
new_logins() {
  mkdir -p "$FAKE_HOME/.codex" "$FAKE_HOME/.pi/agent"
  echo '{"tokens": {"refresh_token": "made up"}}' > "$FAKE_HOME/.codex/auth.json"
  echo '{"openai-codex": {"refresh": "made up"}}' > "$FAKE_HOME/.pi/agent/auth.json"
}
new_logins
export HOME="$FAKE_HOME"
unset CODEX_HOME PI_CODING_AGENT_DIR

# --- stubs, written once -------------------------------------------------------
STUBS="$TMP/stubs"; mkdir -p "$STUBS/bin"

# agent CLIs on PATH
printf '#!/bin/sh\necho "codex-cli 0.179.0"\n' > "$STUBS/bin/codex"
printf '#!/bin/sh\necho "2.1.300 (Claude Code)"\n' > "$STUBS/bin/claude"
printf '#!/bin/sh\necho "1.14.0"\n' > "$STUBS/bin/opencode"
printf '#!/bin/sh\necho "0.83.0"\n' > "$STUBS/bin/pi"
chmod +x "$STUBS/bin/codex" "$STUBS/bin/claude" "$STUBS/bin/opencode" "$STUBS/bin/pi"

# preflight lib: agent_preflight reads its verdict from $CTL/preflight.<agent>
# ("ok", "not_run<TAB>reason", "garbage", "rc2"), defaulting to ok.
cat > "$STUBS/preflight.sh" <<'EOF'
agent_preflight() {
  local f="$CTL/preflight.$1" v on
  on="$(codex --version | awk '{print $2}')"
  echo "$1 $(codex --version)" >> "$CTL/preflight.saw"
  # "preflight.<agent>@<version>" answers only while that codex is on PATH.
  if [[ -f "$f@$on" ]]; then f="$f@$on"; fi
  if [[ -f "$f" ]]; then v="$(cat "$f")"; else v=ok; fi
  case "$v" in
    rc2) echo "stub could not decide" >&2; return 2 ;;
    *) printf '%s\n' "$v"; return 0 ;;
  esac
}
EOF

# run-cell stub. Behaviour for attempt N of a cell comes from $CTL/rc.<cell>.<N>:
#   staged            a bundle with verdict STAGED
#   error             a bundle with verdict ERROR / error "daemon_not_ready"
#   prestage:<rc>:<t> exit <rc> with <t> on stderr, no bundle
#   hang              exec sleep, to be stopped by the timeout
#   moveref           a bundle with STAGED, and a new commit in the repo
#   touchreplay       a bundle with STAGED, and an untracked file under replaydata/
#   replacelogin      a bundle with STAGED, and a new file where the login link was
#   breaklogin        a bundle with STAGED, and garbage written through the link
#   leaveserver       a bundle with STAGED, and a process that codex's app-server.sh
#                     takes for the home's background server
# default: staged.
cat > "$STUBS/run-cell.sh" <<'EOF'
#!/usr/bin/env bash
agent="$1"; cell="$2"
n=$(( $(grep -c "^$agent $cell " "$CTL/run-cell.calls" 2>/dev/null || true) + 1 ))
echo "$agent $cell $n" >> "$CTL/run-cell.calls"
{ echo "HOME=$IRRLICHT_ONBOARD_HOME"; echo "BIND=$IRRLICHT_ONBOARD_BIND_ADDR"; echo "RUNS=$IRRLICHT_ONBOARD_RUNS_DIR"; } > "$CTL/env.$agent.$cell.$n"
{ echo "TMUX=${TMUX-unset}"; echo "TMUX_TMPDIR=${TMUX_TMPDIR-unset}"; echo "STUB_NO_UPDATE=${STUB_NO_UPDATE-unset}"; } >> "$CTL/env.$agent.$cell.$n"
{ echo "CLAUDE=${CLAUDE_CONFIG_DIR-unset}"; echo "CLAUDE_FILES=$(find "${CLAUDE_CONFIG_DIR:-/nonexistent}" -mindepth 1 2>/dev/null | wc -l | tr -d ' ')"; [[ -d "${CLAUDE_CONFIG_DIR:-/nonexistent}" ]] && echo CLAUDE_DIR=yes; } >> "$CTL/env.$agent.$cell.$n"
home="${CODEX_HOME:-}"; [[ "$agent" == pi ]] && home="${PI_CODING_AGENT_DIR:-}"
if [[ -n "$home" ]]; then
  { echo "AGENT_HOME=$home"; echo "LOGIN=$(readlink "$home/auth.json")"; echo "SETTINGS=$(cat "$home/config.toml" "$home/settings.json" 2>/dev/null)"; } >> "$CTL/env.$agent.$cell.$n"
  # Something a session leaves behind, a link to a folder outside included.
  mkdir -p "$home/sessions"; : > "$home/sessions/x.jsonl"; ln -sfn "$HOME" "$home/out"
fi
case "$agent" in
  codex) v="$(codex --version | awk '{print $2}')" ;;
  pi) v="$(pi --version)" ;;
  claudecode) v="$(claude --version | awk '{print $1}')" ;;
  opencode) v="$(opencode --version)" ;;
  *) v=unknown ;;
esac
vs="$v"; ve="$v"
# "<start> <end>" overrides what the run records.
[[ -f "$CTL/ver.$cell.$n" ]] && read -r vs ve < "$CTL/ver.$cell.$n"
beh="staged"; [[ -f "$CTL/rc.$cell.$n" ]] && beh="$(cat "$CTL/rc.$cell.$n")"
mk() { # <verdict> [<error>]
  local b="$IRRLICHT_ONBOARD_RUNS_DIR/$agent/$cell-20261221-0300$n"
  mkdir -p "$b"
  # "sess.<cell>.<n>": the rollout header's cli_version; default the CLI's own.
  # An empty file stages a transcript with no header.
  if [[ "$agent" == codex && "$1" == STAGED ]]; then
    local t="$b/replaydata/agents/codex/scenarios/$cell" sv="$v"
    mkdir -p "$t"
    [[ -f "$CTL/sess.$cell.$n" ]] && sv="$(cat "$CTL/sess.$cell.$n")"
    if [[ -n "$sv" ]]; then
      jq -nc --arg v "$sv" '{type: "session_meta", payload: {cli_version: $v}}' > "$t/transcript.jsonl"
    else
      echo '{"type":"event_msg","payload":{}}' > "$t/transcript.jsonl"
    fi
  fi
  jq -n --arg v "$1" --arg e "${2:-}" --arg s "$cell" --arg vs "$vs" --arg ve "$ve" \
    '{verdict: $v, error: $e, scenario: $s, agent_cli_version_start: $vs, agent_cli_version_end: $ve}' > "$b/run-manifest.json"
}
case "$beh" in
  staged) mk STAGED ;;
  error) mk ERROR daemon_not_ready ;;
  prestage:*) rest="${beh#prestage:}"; echo "${rest#*:}" >&2; exit "${rest%%:*}" ;;
  hang) exec sleep 60 ;;
  moveref) mk STAGED; git -C "$NIGHTLY_REPO_ROOT" -c user.email=t@t -c user.name=t commit -q --allow-empty -m moved ;;
  replacelogin) mk STAGED; rm "$home/auth.json"; echo '{"tokens": {"refresh_token": "new"}}' > "$home/auth.json" ;;
  breaklogin) mk STAGED; echo '{"tokens": ' > "$home/auth.json" ;;
  leaveserver)
    mk STAGED; d="$home/app-server-daemon"; mkdir -p "$d"
    printf 'for _ in $(seq 1 600); do sleep 0.1; done\n' > "$d/codex"
    bash "$d/codex" app-server --stand-in </dev/null >/dev/null 2>&1 &
    jq -n --argjson pid $! '{pid: $pid}' > "$d/daemon.pid" ;;
  touchreplay) mk STAGED; : > "$NIGHTLY_REPO_ROOT/replaydata/agents/stray.txt" ;;
esac
exit 0
EOF
chmod +x "$STUBS/run-cell.sh"

# agent-install stub: logs each install to $CTL/install.calls, fails with the
# code in $CTL/install.<agent>.<version> when there is one, and otherwise writes
# a prefix whose CLI prints the version. --env answers from $CTL/installenv.
cat > "$STUBS/agent-install.sh" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == --env ]]; then
  cat "$CTL/installenv" 2>/dev/null || echo "none known: stub"
  exit 0
fi
echo "$1 $2" >> "$CTL/install.calls"
if [[ -f "$CTL/install.$1.$2" ]]; then
  echo "npm output" >&2; echo "stub install of $1 $2 failed" >&2; exit "$(cat "$CTL/install.$1.$2")"
fi
bin="$CTL/prefix/$1/$2/bin"; mkdir -p "$bin"
case "$1" in
  codex) name=codex; line="codex-cli $2" ;;
  claudecode) name=claude; line="$2 (Claude Code)" ;;
  *) name="$1"; line="$2" ;;
esac
printf '#!/bin/sh\necho "%s"\n' "$line" > "$bin/$name"; chmod +x "$bin/$name"
echo "$bin"
EOF

# of: the verbs that need a staged run or the network are answered from $CTL;
# everything else (`nightly grade`, `nightly report`) is the real binary.
cat > "$STUBS/of" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
  "release latest") [[ -f "$CTL/latest-fails" ]] && { echo "of release latest: boom" >&2; exit 2; }; echo 0.180.0; exit 0 ;;
  "nightly select")
    agent=""; while [[ $# -gt 0 ]]; do [[ "$1" == --agent ]] && agent="$2"; shift; done
    if [[ -f "$CTL/select.$agent" ]]; then cat "$CTL/select.$agent"; else echo basic-turn; fi; exit 0 ;;
  "record check")
    b="$3"; tag="$(basename "$(dirname "$(dirname "$b")")")"
    code=0; [[ -f "$CTL/check.$tag" ]] && code="$(cat "$CTL/check.$tag")"
    case "$code" in
      0) echo '{"verdict":"green","axes":[{"axis":"state","verdict":"pass","summary":"3/3 phases passed"}]}' ;;
      known) echo '{"verdict":"green","axes":[{"axis":"state","verdict":"known_failing","summary":"0/3 phases passed"}]}'; exit 0 ;;
      1) echo '{"verdict":"red","axes":[{"axis":"state","verdict":"fail"}]}' ;;
      *) echo '{"verdict":"ungradable","reason":"stub cannot grade"}' ;;
    esac
    exit "$code" ;;
  "shape "*|"shape ") cat "$CTL/shape.json" 2>/dev/null; exit "$(cat "$CTL/shape" 2>/dev/null || echo 0)" ;;
  "status --agent")
    echo '{"scenarios":[{"name":"basic-turn","cells":{"codex":{"recording_name":"rec1"},"claudecode":{"recording_name":"rec1"}}}]}'; exit 0 ;;
esac
exec "$REAL_OF" "$@"
EOF
chmod +x "$STUBS/of"

# --- a throwaway repo per case ---------------------------------------------------
# new_case <name>: sets CTL, CASE, NREPO; a git repo with a minimal catalog and
# a driver for each stubbed agent. All state of the case lives under $CASE.
new_case() {
  CASE="$TMP/$1"; CTL="$CASE/ctl"; NREPO="$CASE/repo"
  mkdir -p "$CTL" "$NREPO/replaydata/agents/codex" "$NREPO/replaydata/agents/claudecode" "$NREPO/replaydata/agents/hermes" "$NREPO/replaydata/agents/opencode"
  : > "$NREPO/replaydata/agents/opencode/driver.sh"
  : > "$NREPO/replaydata/agents/codex/driver.sh"
  cp "$SESSION_VERSIONS" "$NREPO/replaydata/agents/codex/session-versions.sh" || exit 1
  : > "$NREPO/replaydata/agents/claudecode/driver.sh"
  : > "$NREPO/replaydata/agents/hermes/driver.sh"
  printf '{"meta":{"verified_versions":{"codex":"0.147.0","claudecode":"2.1.260"}}}\n' > "$NREPO/replaydata/agents/scenarios.json"
  git -C "$NREPO" init -q . && git -C "$NREPO" add -A &&
    git -C "$NREPO" -c user.email=t@t -c user.name=t commit -q -m base || { echo "  FAIL: cannot create the case repo" >&2; exit 1; }
  NIGHTS="$CASE/nights"
}

# night <extra nightly.sh args...>: runs the driver; sets RC, OUT (stdout+stderr),
# NIGHT (the night dir, when one was made).
night() {
  RC=0
  OUT="$(CTL="$CTL" REAL_OF="$REAL_OF" NIGHTLY_REPO_ROOT="$NREPO" NIGHTLY_OF="$STUBS/of" \
    NIGHTLY_RUN_CELL="$STUBS/run-cell.sh" NIGHTLY_AGENT_PREFLIGHT_LIB="${PREFLIGHT_LIB:-$STUBS/preflight.sh}" \
    NIGHTLY_AGENT_INSTALL="$STUBS/agent-install.sh" NIGHTLY_HOMES_PARENT="$TMP" \
    IRRLICHT_ONBOARD_NIGHTS_DIR="$NIGHTS" PATH="$STUBS/bin:$PATH" \
    bash "$NIGHTLY" "$@" 2>&1)" || RC=$?
  NIGHT="$(find "$NIGHTS" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | head -n1)"
}

calls() { local n; n="$(grep -c "^$1 $2 " "$CTL/run-cell.calls" 2>/dev/null)"; echo "${n:-0}"; }
# installs [<agent> <version>]: how often the installer ran, for that pair or at all.
installs() { local n; n="$(grep -c "^${1:-}${2:+ $2}" "$CTL/install.calls" 2>/dev/null)"; echo "${n:-0}"; }
report_rc() { RREP=0; "$REAL_OF" nightly report "$NIGHT" > "$CASE/report.out" 2>&1 || RREP=$?; }
agent_field() { jq -r --arg a "$1" ".agents[] | select(.agent == \$a) | .$2" "$NIGHT/night.json"; }

# path_without <bin>: PATH with no <bin> on it. A folder that holds one is replaced
# by a folder of links to everything else in it: /opt/homebrew/bin has jq and bash
# next to the agent CLIs, so it cannot just be dropped.
path_without() {
  local bin="$1" rest="$PATH:" out="" n=0 dir links
  while [[ -n "$rest" ]]; do
    dir="${rest%%:*}"; rest="${rest#*:}"
    if [[ -e "${dir:-.}/$bin" || -L "${dir:-.}/$bin" ]]; then
      n=$((n + 1)); links="$TMP/without-$bin/$n"
      mkdir -p "$links" && ln -s "$(cd "${dir:-.}" && pwd)"/* "$links/" && rm "$links/$bin" || return 1
      dir="$links"
    fi
    out="$out:$dir"
  done
  printf '%s\n' "${out#:}"
}

# Two rows need an agent whose CLI the host does not have. The test makes one
# absent itself, so they say the same on every host: it puts an aider on PATH and
# then takes every aider off it. No case may stub aider into $STUBS/bin.
ABSENT=aider
mkdir -p "$STUBS/host"
printf '#!/bin/sh\necho "aider 0.86.0"\n' > "$STUBS/host/$ABSENT"; chmod +x "$STUBS/host/$ABSENT"
ABSENT_PATH="$(PATH="$STUBS/host:$PATH"; path_without "$ABSENT")" ||
  { echo "  FAIL: cannot take $ABSENT off PATH" >&2; exit 1; }

latest() { night --versions latest "$@"; }
ctl_red() { echo 1 > "$CTL/check.codex-basic-turn-1"; echo 1 > "$CTL/check.codex-basic-turn-2"; }
line_of() { jq -r "select($1) | $2" "$NIGHT/cells.jsonl"; }
commit_case() { git -C "$NREPO" add -A && git -C "$NREPO" -c user.email=t@t -c user.name=t commit -q -m case; }
classify_as() { printf '#!/bin/sh\necho "{\\"code\\":\\"%s\\"}"\n' "$1" > "$CASE/classify.sh"; }

# The parts are not indented under their `if`; each `fi` is marked.
if [[ "$PART" == all || "$PART" == installed ]]; then
echo "== preflight not_run gives NOT RUN and run-cell is never called =="
new_case notrun
printf 'not_run\tdocker is not installed\n' > "$CTL/preflight.codex"
night --agents codex
assert_eq "exit 0 (the night ran to its marker)" "0" "$RC"
assert_eq "run-cell never called" "0" "$(calls codex basic-turn)"
assert_eq "status in night.json" "not_run" "$(agent_field codex status)"
assert_eq "reason carried" "docker is not installed" "$(agent_field codex reason)"
assert_eq "installed version recorded" "0.179.0" "$(agent_field codex installed)"
assert_eq "verified version recorded" "0.147.0" "$(agent_field codex verified)"
assert_eq "latest version recorded" "0.180.0" "$(agent_field codex latest)"
[[ -f "$NIGHT/complete" ]] && pass "complete marker written" || fail "complete marker" "present" "absent"
report_rc
assert_eq "a night where nothing ran is red" "1" "$RREP"
assert_contains "the report says zero cells ran" "zero cells ran" "$(cat "$CASE/report.out")"
assert_contains "the report names the NOT RUN reason" "NOT RUN: docker is not installed" "$(cat "$CASE/report.out")"

echo "== red then green calls run-cell exactly twice =="
new_case redgreen
echo 1 > "$CTL/check.codex-basic-turn-1"
night --agents codex
assert_eq "exit 0" "0" "$RC"
assert_eq "run-cell called exactly twice" "2" "$(calls codex basic-turn)"
assert_eq "two attempts recorded" "2" "$(wc -l < "$NIGHT/cells.jsonl" | tr -d ' ')"
report_rc
assert_eq "the night is yellow (flaky), exit 0" "0" "$RREP"
assert_contains "the cell is a flaky green" "GREEN (flaky)" "$(cat "$CASE/report.out")"

echo "== green first time calls run-cell once =="
new_case green
night --agents codex
assert_eq "run-cell called once" "1" "$(calls codex basic-turn)"
report_rc
assert_eq "green night exits 0" "0" "$RREP"
assert_contains "verdict GREEN" ": GREEN" "$(cat "$CASE/report.out")"
assert_eq "the default installs nothing" "0" "$(installs)"
assert_eq "and asks for no version" "" "$(jq -r '.version_requested' "$NIGHT/cells.jsonl")"

echo "== a known failing cell is named in the report of the night the driver leaves =="
new_case known
echo 1 > "$CTL/check.codex-basic-turn-1"; echo known > "$CTL/check.codex-basic-turn-2"
night --agents codex
report_rc
assert_eq "it is not red" "0" "$RREP"
assert_contains "it says so, with what passed" "| GREEN (flaky) | known failing, no evidence for this version (0/3 phases passed)" "$(cat "$CASE/report.out")"

echo "== red twice stops at two attempts and is a red night =="
new_case redred
echo 1 > "$CTL/check.codex-basic-turn-1"; echo 1 > "$CTL/check.codex-basic-turn-2"
night --agents codex
assert_eq "run-cell called exactly twice, not three times" "2" "$(calls codex basic-turn)"
report_rc
assert_eq "red night exits 1" "1" "$RREP"
assert_contains "the red axis is named" "the spec broke on axis state" "$(cat "$CASE/report.out")"
assert_eq "no control line on an installed night" "0" "$(grep -c '"role":"control"' "$NIGHT/cells.jsonl")"

echo "== an ERROR run is red and retried =="
new_case errorrun
echo error > "$CTL/rc.basic-turn.1"
night --agents codex
assert_eq "retried once" "2" "$(calls codex basic-turn)"
assert_eq "attempt 1 recorded the error code" "daemon_not_ready" "$(jq -r 'select(.attempt == 1) | .error' "$NIGHT/cells.jsonl")"
report_rc
assert_eq "red-then-green is yellow, exit 0" "0" "$RREP"

echo "== a pre-staging rc is NOT RUN with precheck's reason, and is not retried =="
new_case prestage
echo 'prestage:3:driver lacks step type send_keys' > "$CTL/rc.basic-turn.1"
night --agents codex
assert_eq "called once" "1" "$(calls codex basic-turn)"
assert_eq "rc recorded" "3" "$(jq -r '.run_rc' "$NIGHT/cells.jsonl")"
report_rc
assert_contains "the cell is NOT RUN with the reason" "NOT RUN | driver lacks step type send_keys" "$(cat "$CASE/report.out")"

echo "== a failure that leaves the host dirty halts the whole night =="
new_case dirtyhost
printf 'basic-turn\nsession-start\n' > "$CTL/select.codex"
printf '%s\n' 'error' > "$CTL/rc.basic-turn.1"
printf '#!/bin/sh\necho "{\\"code\\":\\"driver_session_leaked\\"}"\n' > "$CASE/classify.sh"
NIGHTLY_CLASSIFY_FAILURE="$CASE/classify.sh" night --agents codex
assert_eq "the triggering cell is not retried" "1" "$(calls codex basic-turn)"
assert_eq "the next cell is never driven" "0" "$(calls codex session-start)"
assert_eq "the undriven cell is recorded as halted" "halted after codex/basic-turn: driver_session_leaked" "$(jq -r 'select(.cell == "session-start") | .halted' "$NIGHT/cells.jsonl")"
[[ -f "$NIGHT/complete" ]] && pass "the marker is still written" || fail "complete marker" "present" "absent"
report_rc
assert_eq "the night is red" "1" "$RREP"
assert_contains "the undriven cell is NOT RUN with the halt reason" "NOT RUN | halted after codex/basic-turn: driver_session_leaked" "$(cat "$CASE/report.out")"
new_case halt2agents
printf 'basic-turn\n' > "$CTL/select.codex"; printf 'basic-turn\n' > "$CTL/select.opencode"
printf '%s\n' 'error' > "$CTL/rc.basic-turn.1"
printf '#!/bin/sh\necho "{\\"code\\":\\"managed_file_restore_failed\\"}"\n' > "$CASE/classify.sh"
NIGHTLY_CLASSIFY_FAILURE="$CASE/classify.sh" night --agents codex,opencode
assert_eq "a halt stops every agent: opencode never driven" "0" "$(calls opencode basic-turn)"

echo "== duplicate --cells and --agents run once =="
new_case dupes
night --agents codex,codex
assert_eq "one run for a duplicated agent" "1" "$(calls codex basic-turn)"

echo "== a relative --night-dir is resolved against the caller's cwd =="
new_case relnight
( cd "$CASE" && CTL="$CTL" REAL_OF="$REAL_OF" NIGHTLY_REPO_ROOT="$NREPO" NIGHTLY_OF="$STUBS/of" NIGHTLY_RUN_CELL="$STUBS/run-cell.sh" \
  NIGHTLY_AGENT_PREFLIGHT_LIB="$STUBS/preflight.sh" PATH="$STUBS/bin:$PATH" bash "$NIGHTLY" --agents codex --night-dir rel-night >/dev/null 2>&1 )
[[ -f "$CASE/rel-night/complete" ]] && pass "night dir created under the caller's cwd" || fail "relative night dir" "$CASE/rel-night/complete" "absent"
[[ ! -e "$NREPO/rel-night" ]] && pass "and not inside the checkout" || fail "relative night dir" "absent from the repo" "present"

echo "== home paths are redacted from recorded reasons =="
new_case redact
printf 'prestage:3:boom at %s/secret/path\n' "$HOME" > "$CTL/rc.basic-turn.1"
night --agents codex
assert_contains "the reason shows ~" "boom at ~/secret/path" "$(jq -r '.stderr' "$NIGHT/cells.jsonl")"

echo "== --shared-host makes claudecode NOT RUN =="
new_case shared
night --agents claudecode,codex,opencode --shared-host
assert_eq "claudecode not run" "not_run" "$(agent_field claudecode status)"
assert_contains "reason names the shared config host" "shared config host" "$(agent_field claudecode reason)"
assert_eq "opencode (righome.Unisolatable) not run too" "not_run" "$(agent_field opencode status)"
assert_contains "and names the shared config host" "shared config host" "$(agent_field opencode reason)"
assert_eq "opencode never driven" "0" "$(calls opencode basic-turn)"
assert_eq "claudecode never driven" "0" "$(calls claudecode basic-turn)"
assert_eq "codex still ran" "1" "$(calls codex basic-turn)"
new_case notshared
night --agents claudecode
assert_eq "without the flag claudecode is ready" "ready" "$(agent_field claudecode status)"
assert_eq "without the flag claudecode is driven" "1" "$(calls claudecode basic-turn)"

echo "== generic preflight: no binary, no driver =="
new_case generic
mkdir -p "$NREPO/replaydata/agents/$ABSENT" && : > "$NREPO/replaydata/agents/$ABSENT/driver.sh"
commit_case
PATH="$ABSENT_PATH" night --agents "$ABSENT"
assert_eq "an agent with no CLI on PATH is NOT RUN" "not_run" "$(agent_field "$ABSENT" status)"
assert_contains "the reason names the missing CLI" "$ABSENT CLI not on PATH" "$(agent_field "$ABSENT" reason)"
printf '#!/bin/sh\necho "Hermes Agent v0.19.0"\n' > "$STUBS/bin/hermes"; chmod +x "$STUBS/bin/hermes"
new_case nodriver
rm "$NREPO/replaydata/agents/hermes/driver.sh"
git -C "$NREPO" add -A && git -C "$NREPO" -c user.email=t@t -c user.name=t commit -q -m nodriver
night --agents hermes
assert_contains "no driver is NOT RUN" "no driver" "$(agent_field hermes reason)"
rm -f "$STUBS/bin/hermes"

echo "== the preflight contract: unparsable output and rc 2 are NOT RUN =="
new_case garbage
echo 'whatever' > "$CTL/preflight.codex"
night --agents codex
assert_eq "garbage output is NOT RUN" "not_run" "$(agent_field codex status)"
assert_contains "and says so" "unparsable answer" "$(agent_field codex reason)"
new_case rc2
echo rc2 > "$CTL/preflight.codex"
night --agents codex
assert_eq "could-not-decide is NOT RUN" "not_run" "$(agent_field codex status)"
assert_contains "and says so" "could not decide: stub could not decide" "$(agent_field codex reason)"

echo "== a missing preflight lib refuses (exit 2), runs nothing =="
new_case nolib
PREFLIGHT_LIB="$CASE/does-not-exist.sh" night --agents codex
assert_eq "exit 2" "2" "$RC"
assert_contains "names the lib" "agent preflight lib is missing" "$OUT"
assert_eq "no night dir" "" "$NIGHT"
assert_eq "run-cell never called" "0" "$(calls codex basic-turn)"
echo '' > "$CASE/empty-lib.sh"
new_case nofunc
PREFLIGHT_LIB="$CASE/empty-lib.sh" night --agents codex
assert_eq "a lib with no agent_preflight function also refuses" "2" "$RC"

echo "== a dirty replaydata/agents refuses (exit 2) =="
new_case dirty
echo stray > "$NREPO/replaydata/agents/codex/stray.txt"
night --agents codex
assert_eq "exit 2" "2" "$RC"
assert_contains "says why" "replaydata/agents/ has uncommitted changes" "$OUT"
assert_eq "run-cell never called" "0" "$(calls codex basic-turn)"
assert_eq "no night dir left behind" "" "$NIGHT"

echo "== the coexist env reaches run-cell and is cleaned up =="
new_case coexist
night --agents codex
envf="$CTL/env.codex.basic-turn.1"
home="$(sed -n 's/^HOME=//p' "$envf")"; bind="$(sed -n 's/^BIND=//p' "$envf")"
[[ -n "$home" ]] && pass "IRRLICHT_ONBOARD_HOME set" || fail "IRRLICHT_ONBOARD_HOME" "non-empty" "empty"
assert_contains "the bind address is loopback" "127.0.0.1:" "$bind"
[[ "$bind" != *":7837" ]] && pass "never production's 7837" || fail "bind port" "not 7837" "$bind"
[[ ! -e "$home" ]] && pass "the night-owned home is removed" || fail "home removed" "gone" "present"
assert_contains "runs root is under the night dir" "$NIGHT/runs/codex-basic-turn-1" "$(sed -n 's/^RUNS=//p' "$envf")"

echo "== the recording daemon does not read the host's Claude history, unless Claude Code is under test =="
new_case claudehistory
mkdir -p "$CASE/host-claude/projects"; : > "$CASE/host-claude/projects/old.jsonl"
CLAUDE_CONFIG_DIR="$CASE/host-claude" night --agents codex,claudecode
envf="$CTL/env.codex.basic-turn.1"
assert_eq "a codex cell gets a Claude folder that exists" "CLAUDE_DIR=yes" "$(grep '^CLAUDE_DIR=' "$envf")"
assert_eq "and holds nothing" "CLAUDE_FILES=0" "$(grep '^CLAUDE_FILES=' "$envf")"
assert_eq "a claudecode cell keeps the host's own" "CLAUDE=$CASE/host-claude" "$(grep '^CLAUDE=' "$CTL/env.claudecode.basic-turn.1")"

echo "== --dry-run: census only, nothing written, nothing driven =="
new_case dry
printf 'not_run\tdocker is not installed\n' > "$CTL/preflight.hermes"
printf '#!/bin/sh\necho "Hermes Agent v0.19.0"\n' > "$STUBS/bin/hermes"; chmod +x "$STUBS/bin/hermes"
night --agents codex,hermes --dry-run
rm -f "$STUBS/bin/hermes"
assert_eq "exit 0" "0" "$RC"
assert_eq "no night dir" "" "$NIGHT"
assert_eq "run-cell never called" "0" "$(calls codex basic-turn)"
assert_contains "census lists codex ready" "READY: 1 cell(s)" "$OUT"
assert_contains "census lists hermes NOT RUN with its reason" "NOT RUN: docker is not installed" "$OUT"
assert_contains "census shows installed and verified" "0.179.0" "$OUT"

echo "== a lookup error is recorded as unknown, never as up to date =="
new_case latestfails
touch "$CTL/latest-fails"
night --agents codex
assert_eq "no latest recorded" "" "$(agent_field codex latest)"
assert_contains "the error is recorded" "boom" "$(agent_field codex latest_error)"
report_rc
assert_contains "the report says unknown" "unknown (" "$(cat "$CASE/report.out")"

echo "== a moved ref or touched replaydata/ turns the night red =="
new_case moved
echo moveref > "$CTL/rc.basic-turn.1"
night --agents codex
[[ "$(jq -r '.ref' "$NIGHT/night.json")" != "$(jq -r '.ref_end' "$NIGHT/night.json")" ]] && pass "ref_end differs from ref" || fail "ref moved" "different" "same"
report_rc
assert_eq "red" "1" "$RREP"
assert_contains "names the ref" "the ref moved during the night" "$(cat "$CASE/report.out")"
new_case touched
echo touchreplay > "$CTL/rc.basic-turn.1"
night --agents codex
assert_eq "replaydata_changed recorded" "true" "$(jq -r '.replaydata_changed' "$NIGHT/night.json")"
report_rc
assert_eq "red" "1" "$RREP"
assert_contains "names replaydata" "replaydata/ changed during the night" "$(cat "$CASE/report.out")"
new_case untouched
night --agents codex
assert_eq "a quiet night records replaydata_changed false" "false" "$(jq -r '.replaydata_changed' "$NIGHT/night.json")"
assert_eq "and ref_end equals ref" "$(jq -r '.ref' "$NIGHT/night.json")" "$(jq -r '.ref_end' "$NIGHT/night.json")"

echo "== a format change turns a green cell yellow =="
new_case shapechanged
echo 1 > "$CTL/shape"
night --agents codex
report_rc
assert_eq "yellow night exits 0" "0" "$RREP"
assert_contains "the cell is YELLOW" "YELLOW" "$(cat "$CASE/report.out")"

echo "== a hung cell is stopped at the timeout, recorded as rc 124, and halts the night =="
new_case hang
printf 'basic-turn\nsession-start\n' > "$CTL/select.codex"
echo hang > "$CTL/rc.basic-turn.1"
NIGHTLY_CELL_TIMEOUT=1 night --agents codex
assert_eq "the attempt timed out" "124" "$(jq -r 'select(.cell == "basic-turn") | .run_rc' "$NIGHT/cells.jsonl")"
assert_eq "no retry after a timeout" "1" "$(calls codex basic-turn)"
assert_eq "the next cell is never driven" "0" "$(calls codex session-start)"
assert_eq "halted with the timeout reason" "halted after codex/basic-turn: timeout" "$(jq -r 'select(.cell == "session-start") | .halted' "$NIGHT/cells.jsonl")"
report_rc
assert_eq "red night" "1" "$RREP"
assert_contains "no manifest and a non pre-staging rc is red" "left no run manifest" "$(cat "$CASE/report.out")"

fi # the installed part

if [[ "$PART" == all || "$PART" == latest ]]; then
# ---- --versions latest (#2231, phase N2) -------------------------------------
# The host's codex is 0.179.0, the latest release 0.180.0, the verified 0.147.0.
THREE_VERSIONS='"\(.version_requested) \(.version_start) \(.version_end)"'

echo "== latest: the version under test is installed, on PATH, and proven =="
new_case l_green
echo "STUB_NO_UPDATE=1" > "$CTL/installenv"
before="$(cksum < "$STUBS/bin/codex")"
TMUX=/tmp/someone-elses,1,0 latest --agents codex
assert_eq "exit 0" "0" "$RC"
assert_eq "one install, of the latest" "codex 0.180.0" "$(cat "$CTL/install.calls")"
assert_eq "preflight saw the version under test" "codex codex-cli 0.180.0" "$(cat "$CTL/preflight.saw")"
assert_eq "the run asked for it, started and ended on it" "0.180.0 0.180.0 0.180.0" "$(line_of true "$THREE_VERSIONS")"
assert_eq "the installed version is still recorded" "0.179.0" "$(agent_field codex installed)"
assert_eq "the version under test is recorded" "0.180.0" "$(agent_field codex tested)"
envf="$CTL/env.codex.basic-turn.1"
assert_eq "the self-update switch reached the run" "STUB_NO_UPDATE=1" "$(grep '^STUB_NO_UPDATE=' "$envf")"
assert_eq "TMUX is cleared, so TMUX_TMPDIR decides the server" "TMUX=unset" "$(grep '^TMUX=' "$envf")"
tdir="$(sed -n 's/^TMUX_TMPDIR=//p' "$envf")"
assert_contains "the run has a tmux directory of its own" "/tmp/irr-tmux." "$tdir"
[[ ! -e "$tdir" ]] && pass "which is removed at exit" || fail "tmux directory" "gone" "present"
assert_eq "the host's own codex is untouched" "$before" "$(cksum < "$STUBS/bin/codex")"
report_rc
assert_eq "green night" "0" "$RREP"
assert_contains "verdict GREEN" ": GREEN" "$(cat "$CASE/report.out")"

echo "== latest: no install or no lookup is NOT RUN, never the installed version =="
new_case l_installfails
echo 2 > "$CTL/install.codex.0.180.0"
latest --agents codex
assert_eq "a failed install is NOT RUN" "not_run" "$(agent_field codex status)"
assert_eq "with the installer's reason" "installing codex 0.180.0 failed (exit 2): stub install of codex 0.180.0 failed" "$(agent_field codex reason)"
assert_eq "and never driven on the installed version" "0" "$(calls codex basic-turn)"
new_case l_norecipe
echo 3 > "$CTL/install.codex.0.180.0"
latest --agents codex
assert_contains "no recipe is NOT RUN by name" "no install recipe: " "$(agent_field codex reason)"
assert_eq "no recipe is never driven" "0" "$(calls codex basic-turn)"
new_case l_nolookup
touch "$CTL/latest-fails"
latest --agents codex
assert_contains "a failed lookup is NOT RUN by name" "the latest version could not be looked up: of release latest: boom" "$(agent_field codex reason)"
assert_eq "a failed lookup installs nothing" "0" "$(installs)"
assert_eq "a failed lookup is never driven" "0" "$(calls codex basic-turn)"
new_case l_badenv
echo "not an assignment" > "$CTL/installenv"
latest --agents codex
assert_contains "an --env line that is no KEY=VALUE is NOT RUN" "no KEY=VALUE" "$(agent_field codex reason)"

echo "== latest: an agent the night refuses is never installed =="
new_case l_shared
latest --agents claudecode,codex,opencode --shared-host
assert_eq "only codex was installed" "codex 0.180.0" "$(cat "$CTL/install.calls")"
assert_contains "claudecode is NOT RUN" "shared config host" "$(agent_field claudecode reason)"
new_case l_store
mkdir -p "$NREPO/replaydata/agents/opencode-v2" && : > "$NREPO/replaydata/agents/opencode-v2/driver-interactive.sh"
commit_case
latest --agents opencode-v2
assert_contains "a column that drives a running service is NOT RUN" "the version cannot be selected" "$(agent_field opencode-v2 reason)"
assert_eq "and not installed" "0" "$(installs)"
new_case l_noauth
printf 'not_run\tnot logged in\n' > "$CTL/preflight.codex"
latest --agents codex
assert_eq "a preflight not_run still wins" "not logged in" "$(agent_field codex reason)"
assert_eq "a preflight not_run is never driven" "0" "$(calls codex basic-turn)"
new_case l_absent
mkdir -p "$NREPO/replaydata/agents/$ABSENT" && : > "$NREPO/replaydata/agents/$ABSENT/driver.sh"
commit_case
PATH="$ABSENT_PATH" latest --agents "$ABSENT"
assert_eq "an agent missing from the host has no installed version" "" "$(agent_field "$ABSENT" installed)"
assert_eq "an agent missing from the host can still be tested" "ready 0.180.0" "$(agent_field "$ABSENT" status) $(agent_field "$ABSENT" tested)"

echo "== latest: red twice, green on the control is drift, and stays red =="
new_case l_drift
ctl_red
latest --agents codex
assert_eq "two attempts and one control" "3" "$(calls codex basic-turn)"
assert_eq "the control ran on the verified version" "0.147.0 0.147.0 0.147.0" "$(line_of '.role == "control"' "$THREE_VERSIONS")"
assert_eq "the attempts did not" "0.180.0 0.180.0 " "$(line_of '.role == ""' .version_start | tr '\n' ' ')"
report_rc
assert_eq "the night is red" "1" "$RREP"
assert_contains "the cell is red on the version under test, attributed" "codex/basic-turn is red on 0.180.0 (drift)" "$(cat "$CASE/report.out")"
assert_contains "the control's bundle is named" "Control bundle: \`runs/codex-basic-turn-control/" "$(cat "$CASE/report.out")"

echo "== latest: red on both versions is not attributable =="
new_case l_both
ctl_red; echo 1 > "$CTL/check.codex-basic-turn-control"
latest --agents codex
assert_eq "one control, not retried" "3" "$(calls codex basic-turn)"
report_rc
assert_eq "red on both is a red night" "1" "$RREP"
assert_contains "not attributable" "is red on 0.180.0 (not_attributable)" "$(cat "$CASE/report.out")"

echo "== latest: a flaky cell costs no control =="
new_case l_flaky
echo 1 > "$CTL/check.codex-basic-turn-1"
latest --agents codex
assert_eq "red then green runs twice" "2" "$(calls codex basic-turn)"
assert_eq "the control version was never installed" "0" "$(installs codex 0.147.0)"

echo "== latest: a control that cannot run leaves the red unattributed, by name =="
new_case l_ctlinstall
printf 'basic-turn\nsession-start\n' > "$CTL/select.codex"
ctl_red; echo 1 > "$CTL/check.codex-session-start-1"; echo 1 > "$CTL/check.codex-session-start-2"
echo 2 > "$CTL/install.codex.0.147.0"
latest --agents codex
assert_eq "a control that did not install is never driven" "2" "$(calls codex basic-turn)"
assert_eq "a failed control install is tried once per agent" "1" "$(installs codex 0.147.0)"
report_rc
assert_contains "the reason is reported" "the control on 0.147.0 did not run: installing codex 0.147.0 failed (exit 2)" "$(cat "$CASE/report.out")"
assert_contains "unattributed" "is red on 0.180.0 (unattributed)" "$(cat "$CASE/report.out")"
new_case l_ctlpreflight
ctl_red; printf 'not_run\tlogin expired\n' > "$CTL/preflight.codex@0.147.0"
latest --agents codex
assert_eq "a control whose preflight is not ready is never driven" "2" "$(calls codex basic-turn)"
assert_eq "its preflight reason is recorded" "preflight on 0.147.0: login expired" "$(line_of '.role == "control"' .not_run)"

echo "== latest: a run off the requested version is red and gets no control =="
new_case l_mismatch
echo "0.180.0 0.181.0" > "$CTL/ver.basic-turn.1"; echo "0.180.0 unknown" > "$CTL/ver.basic-turn.2"
latest --agents codex
assert_eq "retried once, no control" "2" "$(calls codex basic-turn)"
report_rc
assert_eq "an off-version night is red" "1" "$RREP"
assert_contains "a version that moved is named" "version mismatch: requested 0.180.0, the run started on 0.180.0 and ended on 0.181.0" "$(cat "$CASE/report.out")"
assert_contains "an unreadable one is named" "version unreadable: requested 0.180.0" "$(cat "$CASE/report.out")"

echo "== latest: the version that wrote the session is what counts (#2233) =="
new_case l_session
echo "0.181.0" > "$CTL/sess.basic-turn.1"; : > "$CTL/sess.basic-turn.2"
latest --agents codex
assert_eq "the session's version is recorded" '["0.181.0"]' "$(line_of '.attempt == 1' '.session_versions | tojson')"
assert_eq "one that cannot be read is recorded as unknown" '["unknown"]' "$(line_of '.attempt == 2' '.session_versions | tojson')"
assert_eq "retried once, no control" "2" "$(calls codex basic-turn)"
report_rc
assert_eq "the night is red" "1" "$RREP"
assert_contains "a session of another version is named" "version mismatch: requested 0.180.0, but a session was written by 0.181.0" "$(cat "$CASE/report.out")"
assert_contains "an unreadable session version is named" "the transcript does not say which version wrote its session" "$(cat "$CASE/report.out")"
new_case l_sessionok
latest --agents codex,claudecode
assert_eq "a session of the version under test is green" "1" "$(calls codex basic-turn)"
assert_eq "an agent without the script records none" '[]' "$(line_of '.agent == "claudecode"' '.session_versions | tojson')"

echo "== latest: the halt rule covers control runs, both ways =="
new_case l_haltbefore
echo 1 > "$CTL/check.codex-basic-turn-1"; echo error > "$CTL/rc.basic-turn.2"
classify_as driver_session_leaked
NIGHTLY_CLASSIFY_FAILURE="$CASE/classify.sh" latest --agents codex
assert_eq "a halt prevents the control that was due" "2" "$(calls codex basic-turn)"
assert_eq "and nothing is installed for it" "0" "$(installs codex 0.147.0)"
assert_eq "the control is recorded as halted" "halted after codex/basic-turn: driver_session_leaked" "$(line_of '.role == "control"' .halted)"
new_case l_haltafter
printf 'basic-turn\nsession-start\n' > "$CTL/select.codex"
ctl_red; echo error > "$CTL/rc.basic-turn.3"
classify_as managed_file_restore_failed
NIGHTLY_CLASSIFY_FAILURE="$CASE/classify.sh" latest --agents codex,opencode
assert_eq "a control that dirties the host halts the next cell" "0" "$(calls codex session-start)"
assert_eq "and the next agent" "0" "$(calls opencode basic-turn)"
assert_eq "naming the control" "halted after codex/basic-turn (control on 0.147.0): managed_file_restore_failed" "$(line_of '.cell == "session-start"' .halted)"
[[ -f "$NIGHT/complete" ]] && pass "a control halt still writes the marker" || fail "complete marker after a control halt" "present" "absent"

echo "== latest --dry-run: names both versions, installs nothing =="
new_case l_dry
mkdir -p "$NREPO/replaydata/agents/muse" && : > "$NREPO/replaydata/agents/muse/driver-interactive.sh"
commit_case
latest --agents codex,muse,claudecode --shared-host --dry-run
assert_eq "dry run exits 0" "0" "$RC"
assert_eq "dry run installs nothing" "0" "$(installs)"
assert_eq "dry run drives nothing" "0" "$(calls codex basic-turn)"
assert_eq "dry run leaves no night dir" "" "$NIGHT"
assert_eq "the version under test and the control are shown" "codex 0.179.0 0.180.0 0.147.0 READY: 1 cell(s)" "$(printf '%s\n' "$OUT" | grep '^codex' | tr -s ' ' | sed 's/ $//')"
assert_contains "an agent with no recipe is shown NOT RUN" "NOT RUN: no install recipe for muse" "$OUT"
assert_contains "a shared-host agent too" "NOT RUN: shared config host" "$OUT"

echo "== the night says why it halted =="
new_case l_halted
echo error > "$CTL/rc.basic-turn.1"; classify_as driver_session_leaked
NIGHTLY_CLASSIFY_FAILURE="$CASE/classify.sh" latest --agents codex
assert_eq "night.json carries the halt" "halted after codex/basic-turn: driver_session_leaked" "$(jq -r .halted "$NIGHT/night.json")"

echo "== an unknown --versions value refuses =="
new_case l_badflag
night --versions lates --agents codex
assert_eq "an unknown --versions exits 2" "2" "$RC"
assert_eq "an unknown --versions drives nothing" "0" "$(calls codex basic-turn)"

echo "== the format diff names no path of this host =="
new_case l_shape
echo 1 > "$CTL/shape"; echo "{\"key_paths\": {\"added\": [\"files.$HOME/x\"]}}" > "$CTL/shape.json"
latest --agents codex
assert_eq "a home path in a key is replaced" "+key_paths files.~/x" "$(line_of '.role == ""' .shape_reason)"

fi # the latest part

if [[ "$PART" == all || "$PART" == homes ]]; then
echo "== latest: codex and pi run in a home of their own, with the login linked in =="
env_of() { sed -n "s/^$1=//p" "$CTL/env.$2.basic-turn.$3"; }
logins() { cksum "$FAKE_HOME/.codex/auth.json" "$FAKE_HOME/.pi/agent/auth.json"; }
new_case l_home
mkdir -p "$NREPO/replaydata/agents/pi" && : > "$NREPO/replaydata/agents/pi/driver-interactive.sh"
commit_case
ctl_red; before="$(logins)"
latest --agents codex,pi,claudecode
home="$(env_of AGENT_HOME codex 1)"
assert_contains "codex gets a home" "$TMP/irr-homes." "$home"
assert_eq "its login is a link to the user's" "$FAKE_HOME/.codex/auth.json" "$(env_of LOGIN codex 1)"
assert_eq "its settings switch the update question off and name no model" "check_for_update_on_startup = false" "$(env_of SETTINGS codex 1)"
assert_eq "the control ran in the same home" "$home" "$(env_of AGENT_HOME codex 3)"
assert_eq "pi's login is a link to the user's" "$FAKE_HOME/.pi/agent/auth.json" "$(env_of LOGIN pi 1)"
assert_eq "pi's settings name the provider and no model" '{"defaultProvider": "openai-codex"}' "$(env_of SETTINGS pi 1)"
assert_eq "both logins were checked and are fine, claudecode has none to check" "ok ok " "$(agent_field codex login) $(agent_field pi login) $(agent_field claudecode login)"
[[ ! -e "${home%/*}" ]] && pass "the homes are gone afterwards" || fail "the agents' homes" "gone" "${home%/*}"
assert_eq "what their links point to is untouched" "$before" "$(logins)"

echo "== latest: a home the caller chose is used, and a night of installed versions makes none =="
new_case l_ownhome
mkdir -p "$CASE/chosen"
CODEX_HOME="$CASE/chosen" latest --agents codex
assert_eq "the caller's CODEX_HOME reaches the run" "$CASE/chosen" "$(env_of AGENT_HOME codex 1)"
assert_eq "nothing is linked into it" "" "$(env_of LOGIN codex 1)"
assert_eq "and no login is checked" "" "$(agent_field codex login)"
[[ -d "$CASE/chosen/sessions" ]] && pass "and it is not removed" || fail "the caller's home" "present" "gone"
new_case l_installedhome
night --agents codex
assert_eq "an installed-versions night makes no home" "" "$(env_of AGENT_HOME codex 1)"

echo "== latest: a login the night damaged turns it red =="
new_case l_replaced
echo replacelogin > "$CTL/rc.basic-turn.1"
latest --agents codex
home="$(env_of AGENT_HOME codex 1)"
report_rc
assert_eq "a replaced login link is a red night" "1" "$RREP"
assert_contains "a replaced login link is named" "codex's login: its login file is no longer a link to the real one" "$(cat "$CASE/report.out")"
assert_eq "the token that only the home holds is kept" "new" "$(jq -r .tokens.refresh_token "$home/auth.json" 2>&1)"
assert_contains "and the run says where" "$home is kept" "$OUT"
new_case l_broken
echo breaklogin > "$CTL/rc.basic-turn.1"
latest --agents codex
report_rc
assert_eq "a login that no longer parses is a red night" "1" "$RREP"
assert_contains "a login that no longer parses is named" "codex's login: the real login file no longer parses" "$(cat "$CASE/report.out")"
new_logins

echo "== latest: a home that codex's background server still uses stays =="
new_case l_server
echo leaveserver > "$CTL/rc.basic-turn.1"
latest --agents codex
home="$(env_of AGENT_HOME codex 1)"; pid="$(jq -r .pid "$home/app-server-daemon/daemon.pid" 2>&1)"
assert_eq "the login link is still there for it" "$FAKE_HOME/.codex/auth.json" "$(readlink "$home/auth.json")"
assert_contains "and the run says why" "$home is kept: codex's background server may still run in it (PIDs: $pid)" "$OUT"
[[ "$pid" =~ ^[0-9]+$ ]] && kill "$pid" 2>/dev/null

new_case l_pilogin
mkdir -p "$NREPO/replaydata/agents/pi" && : > "$NREPO/replaydata/agents/pi/driver-interactive.sh"
commit_case
echo '{"other": {"refresh": "made up"}}' > "$FAKE_HOME/.pi/agent/auth.json"
latest --agents pi
assert_contains "a pi login for another provider is NOT RUN" "pi's login has no openai-codex entry" "$(agent_field pi reason)"
assert_eq "and never driven" "0" "$(calls pi basic-turn)"
new_logins

fi # the homes part

if [[ $fails -gt 0 ]]; then
  echo "nightly_test: $fails FAILED"
  exit 1
fi
echo "nightly_test: ALL PASS"
