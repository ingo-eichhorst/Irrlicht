#!/usr/bin/env bash
# codescene-scan_test.sh — drives tools/codescene-scan.sh, and through it
# tools/codescene-report.sh, against a stub curl, without network. A run that
# fails must end non-zero, say its own message, and print no score that is not
# the new analysis'.
#
# The stub's answers follow CodeScene's public API documentation and its own
# open client (codescene-oss/codehealth-mcp), read on 2026-12-29. They are not
# recorded from the server, so this test proves how the scripts treat such
# answers and not that the server sends them.
#
# Every case runs a copy of both scripts in a throwaway checkout under `env -i`
# and a pinned PATH, so the real .env and codescene.io cannot be reached. The
# stub curl exits 64 on a call it does not model.
#
# CODESCENE_SCAN_TEST_SCRIPT=<path> and CODESCENE_REPORT_TEST_SCRIPT=<path> test
# those scripts instead, for trying a mutation without touching the tree.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="${CODESCENE_SCAN_TEST_SCRIPT:-$REPO_ROOT/tools/codescene-scan.sh}"
REPORT_SCRIPT="${CODESCENE_REPORT_TEST_SCRIPT:-$REPO_ROOT/tools/codescene-report.sh}"
TOKEN='stub-token-7e2a9b'

fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() {
    printf 'FAIL: %s\n' "$1"
    [[ $# -gt 1 ]] && printf '      %s\n' "$2"
    fails=$((fails + 1))
}
assert_eq() { if [[ "$1" == "$2" ]]; then pass "$3"; else fail "$3" "expected [$2] got [$1]"; fi; }
assert_has() {
    case "$1" in
        *"$2"*) pass "$3" ;;
        *) fail "$3" "expected [$2] in: $1" ;;
    esac
}
assert_lacks() {
    case "$1" in
        *"$2"*) fail "$3" "did not expect [$2] in: $1" ;;
        *) pass "$3" ;;
    esac
}

for tool in git jq; do
    command -v "$tool" >/dev/null || { echo "FAIL: codescene-scan_test needs '$tool' on PATH"; exit 1; }
done
for script in "$SCRIPT" "$REPORT_SCRIPT"; do
    [[ -f "$script" ]] || { echo "FAIL: $script is missing"; exit 1; }
done
WORK="$(mktemp -d)" || { echo "FAIL: mktemp failed"; exit 1; }
trap 'rm -rf "$WORK"' EXIT

# ── Stub ─────────────────────────────────────────────────────────────────
# curl: logs its argv and answers from the case's directory ($STUB).
#   $STUB/latest-1, latest-2 …  successive answers for analyses/latest; the last
#                               one repeats
#   $STUB/start-status          HTTP status of the start
#   $STUB/start-body            body of its answer
#   $STUB/targets, targets-2    the files to refactor, page 1 and 2
# An answer of the single word DOWN makes that call fail like a dead server, and
# of the single word REFUSED like a server that answers 401. As with real curl,
# the reason needs --show-error, and the 401 is a failure only with --fail.
# sleep is a stub too: it logs its argument and returns at once.
BIN="$WORK/bin"
mkdir -p "$BIN"
for tool in git jq; do ln -s "$(command -v "$tool")" "$BIN/$tool"; done
cat >"$BIN/curl" <<'EOS'
#!/bin/sh
printf 'curl %s\n' "$*" >>"$STUB/calls"
for url; do :; done
cat >>"$STUB/config"
has() { case " $args " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }
args="$*"
die() { if has --show-error; then echo "curl: ($1) stub: $2" >&2; fi; exit "$1"; }
answer() {
  case "$(cat "$1")" in
    DOWN) die 7 'no connection' ;;
    REFUSED)
      if has --fail; then die 22 'error: 401'; fi
      echo '{"error":"stub: who are you"}' ;;
    *) cat "$1" ;;
  esac
}
base=https://api.codescene.io/v2/projects/82148
case "$url" in
  "$base/analyses/latest")
    n=$(($(cat "$STUB/reads" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$STUB/reads"
    while [ ! -f "$STUB/latest-$n" ] && [ "$n" -gt 1 ]; do n=$((n - 1)); done
    answer "$STUB/latest-$n" ;;
  "$base/run-analysis") cat "$STUB/start-body"; echo; answer "$STUB/start-status" ;;
  "$base/analyses/8/technical-debt?refactoring_targets=true&page_size=200&page=1") answer "$STUB/targets" ;;
  "$base/analyses/8/technical-debt?refactoring_targets=true&page_size=200&page=2") answer "$STUB/targets-2" ;;
  *) echo "UNMODELED $url" >>"$STUB/calls"; exit 64 ;;
esac
EOS
cat >"$BIN/sleep" <<'EOS'
#!/bin/sh
echo "sleep $*" >>"$STUB/calls"
EOS
chmod +x "$BIN/curl" "$BIN/sleep"

# ── Worlds ───────────────────────────────────────────────────────────────
analysis() { printf '{"id":%s,"high_level_metrics":{"current_score":3.0,"code_health_weighted_average_current":%s}}' "$1" "$2"; }
START='--request POST'
SCORE_LINE='code health of main:'

# new_world: a main checkout with .env and a linked worktree that runs the
# script. Analysis 7 is the latest; 8 follows, first without a score.
worlds=0
new_world() {
    W="$WORK/world-$((++worlds))"
    STUB="$W/stub"
    mkdir -p "$STUB" "$W/main/tools"
    {
        cp "$SCRIPT" "$W/main/tools/codescene-scan.sh"
        cp "$REPORT_SCRIPT" "$W/main/tools/codescene-report.sh"
        chmod +x "$W/main/tools/"*.sh
        git init -q -b main "$W/main" && git -C "$W/main" add -A &&
            git -C "$W/main" -c user.name=t -c user.email=t@example.invalid \
                -c commit.gpgsign=false commit -qm base &&
            git -C "$W/main" worktree add -q -b work "$W/tree"
    } >"$W/setup.log" 2>&1 || { echo "FAIL: world setup failed"; cat "$W/setup.log"; exit 1; }
    printf 'CODESCENE_API_TOKEN=%s\n' "$TOKEN" >"$W/main/.env"
    analysis 7 8.5 >"$STUB/latest-1"
    analysis 7 8.5 >"$STUB/latest-2"
    analysis 8 null >"$STUB/latest-3"
    analysis 8 9.4149 >"$STUB/latest-4"
    printf 200 >"$STUB/start-status"
    printf '{"ok":"stub"}' >"$STUB/start-body"
    echo '{"result":[{"file":"core/b.go","code_health_score":6.1,"loc":9},{"file":"core/a b.go","code_health_score":4.25,"loc":5}],"page":1,"max_pages":1}' >"$STUB/targets"
    : >"$STUB/calls"
}

# run [argument...]: runs the script in the worktree. Sets OUT, RC and CALLS.
run() {
    OUT=$(cd "$W/tree" && env -i HOME="$W" PATH="${CASE_PATH:-$BIN:/usr/bin:/bin}" LANG=de_DE.UTF-8 \
        STUB="$STUB" CODESCENE_API_TOKEN="${EXPORTED:-}" \
        CODESCENE_SCAN_POLL_SECS="${POLL:-0}" CODESCENE_SCAN_DEADLINE_SECS="${DEADLINE:-60}" \
        /bin/bash tools/codescene-scan.sh "$@" 2>&1 </dev/null)
    RC=$?
    CALLS=$(cat "$STUB/calls")
}
# check <case> <exit> <message>: what every case has to hold.
check() {
    assert_eq "$RC" "$2" "$1: exit $2"
    assert_has "$OUT" "$3" "$1: says so"
    assert_lacks "$OUT$CALLS" "$TOKEN" "$1: the token is in no output and on no command line"
    assert_lacks "$CALLS" UNMODELED "$1: no unexpected request"
}

# ── A run that works ─────────────────────────────────────────────────────
new_world
POLL=7 run
check "new analysis" 0 "code health of main: 9.41 of 10"
assert_has "$OUT" "analysis 8 is done (the one before was 7): https://codescene.io/projects/82148/jobs/8/results" "new analysis: names it and its page"
assert_eq "$(cat "$STUB/reads")" 4 "new analysis: waits past the old one and past one without a score"
assert_eq "$(grep -cF -- "$START" "$STUB/calls")" 1 "new analysis: is started once"
assert_has "$(grep -F -- "$START" "$STUB/calls")" "--header Content-Type: application/json" "new analysis: the start says what it sends"
assert_eq "$(grep -c '^sleep 7$' "$STUB/calls")" 2 "new analysis: pauses between two looks"
assert_eq "$(grep '^curl ' "$STUB/calls" | grep -vc -- '--max-time 60')" 0 "new analysis: every request has a time limit"
assert_eq "$(grep '^curl ' "$STUB/calls" | grep -vF -- "$START" | grep -vc -- '--retry 3 --retry-max-time 60')" 0 "new analysis: every read is retried, for a minute at most"
assert_has "$OUT" "$(printf '(up to 10 of 2):\n   4.25  core/a b.go\n   6.10  core/b.go')" "new analysis: lists the files, lowest score first"
assert_eq "$(sort -u "$STUB/config")" "header = \"Authorization: Bearer $TOKEN\"" "new analysis: curl gets the token on stdin"
assert_eq "$(wc -l <"$STUB/config" | tr -d ' ')" "$(grep -c '^curl ' "$STUB/calls")" "new analysis: every request carries it"

new_world
jq -n '{result: [range(12) | {file: "f\(.)", code_health_score: (12 - .)}]}' >"$STUB/targets"
run
check "twelve files" 0 "(up to 10 of 12):"
assert_eq "$(grep -c '  f[0-9]' <<<"$OUT")" 10 "twelve files: prints ten"
assert_lacks "$OUT" "12.00" "twelve files: leaves out the healthiest"

new_world
echo '{"result":[{"file":"f1","code_health_score":5}],"page":1,"max_pages":2}' >"$STUB/targets"
echo '{"result":[{"file":"f2","code_health_score":3}],"page":2,"max_pages":2}' >"$STUB/targets-2"
run
check "two pages" 0 "$(printf '(up to 10 of 2):\n   3.00  f2\n   5.00  f1')"

new_world
echo DOWN >"$STUB/targets-2"
echo '{"result":[{"file":"f1","code_health_score":5}],"page":1,"max_pages":2}' >"$STUB/targets"
run
check "second page is missing" 1 "could not read the files to refactor"
assert_lacks "$OUT" "f1" "second page is missing: prints no list that looks complete"

new_world
echo CODESCENE_API_TOKEN= >"$W/main/.env"
EXPORTED="$TOKEN" run
check "exported token, empty line in .env" 0 "code health of main: 9.41 of 10"

new_world
echo '{"result":[]}' >"$STUB/targets"
run
check "no file to refactor" 0 "CodeScene names no file to refactor"

# ── Refusals: nothing is started ─────────────────────────────────────────
new_world
rm "$W/main/.env"
run
check "no token" 2 "CODESCENE_API_TOKEN is not set (put it in"
assert_eq "$CALLS" "" "no token: asks nothing"

new_world
echo CODESCENE_PROJECT_ID=../7 >>"$W/main/.env"
run
check "odd project id" 2 "CODESCENE_PROJECT_ID is not a number: ../7"
assert_eq "$CALLS" "" "odd project id: asks nothing"

new_world
POLL=soon run
check "odd poll time" 2 "not a number of seconds: soon"
assert_eq "$CALLS" "" "odd poll time: asks nothing"

new_world
DEADLINE=1h run
check "odd deadline" 2 "not a number of seconds: 1h"
assert_eq "$CALLS" "" "odd deadline: asks nothing"

for tool in curl jq; do
    new_world
    mkdir "$W/bin"
    for other in git curl jq dirname; do
        [[ "$other" == "$tool" ]] || ln -s "$(PATH="$BIN:$PATH" command -v "$other")" "$W/bin/$other"
    done
    CASE_PATH="$W/bin" run
    check "no $tool" 2 "'$tool' is not on PATH"
    assert_eq "$CALLS" "" "no $tool: asks nothing"
done

new_world
rm -rf "$W/tree/.git"
run
check "no git checkout" 2 "is not a git checkout"
assert_eq "$CALLS" "" "no git checkout: asks nothing"

new_world
run --now
check "unknown option" 2 "usage:"
assert_eq "$CALLS" "" "unknown option: asks nothing"

while IFS='|' read -r name answer message; do
    new_world
    printf '%s' "$answer" >"$STUB/latest-1"
    run
    check "before the start: $name" 2 "$message"
    assert_lacks "$CALLS" "$START" "before the start: $name: starts nothing"
done <<'EOS'
no connection|DOWN|could not read the latest analysis
its reason|DOWN|curl: (7) stub: no connection
refused token|REFUSED|curl: (22) stub: error: 401
not JSON|<html>sign in</html>|could not read the latest analysis
no id|{"high_level_metrics":{}}|the latest analysis came back without an id
empty answer||the latest analysis came back without an id
EOS

# ── The start ────────────────────────────────────────────────────────────
while IFS='|' read -r status message; do
    new_world
    printf %s "$status" >"$STUB/start-status"
    printf '{"error":"stub reason for %s"}' "$TOKEN" >"$STUB/start-body"
    run
    check "start answers $status" 1 "$message"
    assert_lacks "$OUT" "$SCORE_LINE" "start answers $status: prints no score"
done <<'EOS'
401|(HTTP 401): {"error":"stub reason for <token>"} The token can read; it may lack the right to start an analysis.
403|(HTTP 403): {"error":"stub reason for <token>"} The token can read; it may lack the right to start an analysis.
409|did not start an analysis (HTTP 409): {"error":"stub reason for <token>"}
500|did not start an analysis (HTTP 500): {"error":"stub reason for <token>"}
DOWN|it may or may not run, see https://codescene.io/projects/82148
EOS

# ── The wait ─────────────────────────────────────────────────────────────
# With a deadline of 0 the first look after the start is the last.
while IFS='|' read -r name answer; do
    new_world
    printf '%s' "$answer" >"$STUB/latest-2"
    DEADLINE=0 run
    check "deadline: $name" 1 "no finished analysis newer than 7 after"
    assert_lacks "$OUT" "$SCORE_LINE" "deadline: $name: prints no score, not even the old one"
done <<EOS
the old analysis is still the latest|$(analysis 7 8.5)
the new one has no score|$(analysis 8 null)
EOS

while IFS='|' read -r name answer message; do
    new_world
    printf '%s' "$answer" >"$STUB/latest-3"
    run
    check "during the wait: $name" 1 "$message"
    assert_lacks "$OUT" "$SCORE_LINE" "during the wait: $name: prints no score"
done <<'EOS'
server error|DOWN|the new one may still run
no id|{"high_level_metrics":{"code_health_weighted_average_current":9.9}}|the latest analysis came back without an id
EOS

# ── The files to refactor ────────────────────────────────────────────────
while IFS='|' read -r name answer message; do
    new_world
    printf '%s' "$answer" >"$STUB/targets"
    run
    check "files: $name" 1 "$message"
    assert_lacks "$OUT" "names no file to refactor" "files: $name: does not say there are none"
done <<'EOS'
server error|DOWN|could not read the files to refactor
not JSON|<html>|could not read the files to refactor
odd page count|{"result":[],"max_pages":"x"}|page 1 of the files to refactor is no list
no list|{"error":"no"}|the files to refactor came back without a path or a score each
a row without a score|{"result":[{"file":"a","code_health_score":1},{"file":"b"}]}|the files to refactor came back without a path or a score each
a row without a path|{"result":[{"code_health_score":1}]}|the files to refactor came back without a path or a score each
empty answer||page 1 of the files to refactor is no list
EOS

if [[ $fails -gt 0 ]]; then
    printf '%s assertion(s) failed\n' "$fails"
    exit 1
fi
echo "codescene-scan_test: all cases passed"
