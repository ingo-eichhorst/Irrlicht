#!/usr/bin/env bash
# nightly_test.sh — drives scripts/nightly.sh (#2231, phase N1) end to end under
# stubs, and grades the night it records with the REAL `of nightly grade|report`.
#
# What is stubbed, and what is not. Stubbed: run-cell.sh (NIGHTLY_RUN_CELL: a
# live cell costs a paid model turn), the agent preflight lib from #2234
# (NIGHTLY_AGENT_PREFLIGHT_LIB; this phase codes against its fixed contract),
# the agent CLIs on PATH, and the `of` verbs that read a staged run or the
# network (`record check`, `shape`, `release latest`, `nightly select`,
# `status`). Not stubbed: nightly.sh itself, precheck.sh's version table,
# lib/cli-version.sh, and `of nightly grade|report`, built from this checkout,
# so a retry decision and a verdict here are the shipped judge's.
#
# Cases: preflight not_run gives NOT RUN and never calls run-cell; red then green
# calls run-cell exactly twice; red twice stops at two; --shared-host skips
# claudecode; a missing preflight lib exits 2; a dirty replaydata/agents refuses;
# a pre-staging rc is NOT RUN; the coexist env reaches run-cell; --dry-run
# writes nothing; a moved ref or touched replaydata/ turns the night red; a hung
# cell is stopped at the timeout.
#
# Bash 3.2 compatible (the test and the script it drives).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
NIGHTLY="$DIR/../nightly.sh"
REPO="$(cd "$DIR/../../../.." && pwd)"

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

# --- stubs, written once -------------------------------------------------------
STUBS="$TMP/stubs"; mkdir -p "$STUBS/bin"

# agent CLIs on PATH
printf '#!/bin/sh\necho "codex-cli 0.179.0"\n' > "$STUBS/bin/codex"
printf '#!/bin/sh\necho "2.1.300 (Claude Code)"\n' > "$STUBS/bin/claude"
printf '#!/bin/sh\necho "1.14.0"\n' > "$STUBS/bin/opencode"
chmod +x "$STUBS/bin/codex" "$STUBS/bin/claude" "$STUBS/bin/opencode"

# preflight lib: agent_preflight reads its verdict from $CTL/preflight.<agent>
# ("ok", "not_run<TAB>reason", "garbage", "rc2"), defaulting to ok.
cat > "$STUBS/preflight.sh" <<'EOF'
agent_preflight() {
  local f="$CTL/preflight.$1" v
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
# default: staged.
cat > "$STUBS/run-cell.sh" <<'EOF'
#!/usr/bin/env bash
agent="$1"; cell="$2"
n=$(( $(grep -c "^$agent $cell " "$CTL/run-cell.calls" 2>/dev/null || true) + 1 ))
echo "$agent $cell $n" >> "$CTL/run-cell.calls"
{ echo "HOME=$IRRLICHT_ONBOARD_HOME"; echo "BIND=$IRRLICHT_ONBOARD_BIND_ADDR"; echo "RUNS=$IRRLICHT_ONBOARD_RUNS_DIR"; } > "$CTL/env.$agent.$cell.$n"
beh="staged"; [[ -f "$CTL/rc.$cell.$n" ]] && beh="$(cat "$CTL/rc.$cell.$n")"
mk() { # <verdict> [<error>]
  local b="$IRRLICHT_ONBOARD_RUNS_DIR/$agent/$cell-20261221-0300$n"
  mkdir -p "$b"
  jq -n --arg v "$1" --arg e "${2:-}" --arg s "$cell" '{verdict: $v, error: $e, scenario: $s}' > "$b/run-manifest.json"
}
case "$beh" in
  staged) mk STAGED ;;
  error) mk ERROR daemon_not_ready ;;
  prestage:*) rest="${beh#prestage:}"; echo "${rest#*:}" >&2; exit "${rest%%:*}" ;;
  hang) exec sleep 60 ;;
  moveref) mk STAGED; git -C "$NIGHTLY_REPO_ROOT" -c user.email=t@t -c user.name=t commit -q --allow-empty -m moved ;;
  touchreplay) mk STAGED; : > "$NIGHTLY_REPO_ROOT/replaydata/agents/stray.txt" ;;
esac
exit 0
EOF
chmod +x "$STUBS/run-cell.sh"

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
      0) echo '{"verdict":"green"}' ;;
      1) echo '{"verdict":"red","axes":[{"axis":"state","verdict":"fail"}]}' ;;
      *) echo '{"verdict":"ungradable","reason":"stub cannot grade"}' ;;
    esac
    exit "$code" ;;
  "shape "*|"shape ") exit "$(cat "$CTL/shape" 2>/dev/null || echo 0)" ;;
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
    IRRLICHT_ONBOARD_NIGHTS_DIR="$NIGHTS" PATH="$STUBS/bin:$PATH" \
    bash "$NIGHTLY" "$@" 2>&1)" || RC=$?
  NIGHT="$(find "$NIGHTS" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | head -n1)"
}

calls() { local n; n="$(grep -c "^$1 $2 " "$CTL/run-cell.calls" 2>/dev/null)"; echo "${n:-0}"; }
report_rc() { RREP=0; "$REAL_OF" nightly report "$NIGHT" > "$CASE/report.out" 2>&1 || RREP=$?; }
agent_field() { jq -r --arg a "$1" ".agents[] | select(.agent == \$a) | .$2" "$NIGHT/night.json"; }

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

echo "== red twice stops at two attempts and is a red night =="
new_case redred
echo 1 > "$CTL/check.codex-basic-turn-1"; echo 1 > "$CTL/check.codex-basic-turn-2"
night --agents codex
assert_eq "run-cell called exactly twice, not three times" "2" "$(calls codex basic-turn)"
report_rc
assert_eq "red night exits 1" "1" "$RREP"
assert_contains "the red axis is named" "the spec broke on axis state" "$(cat "$CASE/report.out")"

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
# The no-binary row needs an agent whose CLI is absent from THIS host's PATH:
# the first of these that is. None absent means the row cannot be observed, and
# that fails rather than passing.
ABSENT=""
for pair in hermes:hermes muse:muse kiro-cli:kiro-cli copilot:copilot deepseek-harness:dsh aider:aider; do
  if ! command -v "${pair#*:}" >/dev/null 2>&1; then ABSENT="${pair%%:*}"; ABSENT_BIN="${pair#*:}"; break; fi
done
if [[ -z "$ABSENT" ]]; then
  fail "no-binary row" "an agent CLI absent from PATH" "every candidate is installed on this host"
else
  new_case generic
  mkdir -p "$NREPO/replaydata/agents/$ABSENT" && : > "$NREPO/replaydata/agents/$ABSENT/driver.sh"
  git -C "$NREPO" add -A && git -C "$NREPO" -c user.email=t@t -c user.name=t commit -q -m absent
  night --agents "$ABSENT"
  assert_eq "an agent with no CLI on PATH is NOT RUN" "not_run" "$(agent_field "$ABSENT" status)"
  assert_contains "the reason names the missing CLI" "$ABSENT_BIN CLI not on PATH" "$(agent_field "$ABSENT" reason)"
fi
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

if [[ $fails -gt 0 ]]; then
  echo "nightly_test: $fails FAILED"
  exit 1
fi
echo "nightly_test: ALL PASS"
