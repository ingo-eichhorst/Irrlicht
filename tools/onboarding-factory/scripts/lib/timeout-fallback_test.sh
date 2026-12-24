#!/usr/bin/env bash
# timeout-fallback_test.sh — the stand-in for timeout(1) (#2233) does what the
# headless drivers rely on, and steps aside where the real one is installed.
#
# The stand-in is driven by its path, so every row judges it on a host with
# coreutils too. The last section checks that each driver calls timeout in the
# one form the stand-in takes.
set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$DIR/../../../.." && pwd)"
T="$DIR/timeout-fallback/timeout"
fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() { if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1" "$2" "$3"; fi; return 0; }

[[ -x "$T" ]] || { echo "  FAIL: $T is missing or not executable" >&2; exit 1; }
TMP="$(mktemp -d "${TMPDIR:-/tmp}/timeout-fallback.XXXXXX")" || exit 1
trap 'rm -rf "$TMP"' EXIT

echo "== a command that ends in time =="
out="$(printf 'from stdin' | "$T" --signal=SIGINT --kill-after=10 30 sh -c 'cat; printf " %s|" "$@"; exit 7' x "a b" c)"; rc=$?
assert_eq "its exit status is passed on" "7" "$rc"
assert_eq "its stdin, stdout and arguments are its own" "from stdin a b| c|" "$out"
"$T" --signal=SIGINT --kill-after=10 30 no-such-command-here 2>/dev/null
assert_eq "a command that does not exist is 127" "127" "$?"

echo "== a command that runs too long =="
# The driver may run as a background job, where bash hands on SIGINT ignored; the
# stand-in must still deliver it. The grandchild is what an agent CLI leaves
# running when only its wrapper is signalled; it does not ignore INT, which no
# timeout could reach it through.
cat > "$TMP/slow.sh" <<'SLOW'
trap 'echo "got INT" >> "$1"; exit 0' INT
perl -e '$SIG{INT} = "DEFAULT"; exec "sleep", "47"' & echo $! > "$1.grandchild"
wait
SLOW
start=$SECONDS
"$T" --signal=SIGINT --kill-after=10 1 bash "$TMP/slow.sh" "$TMP/slow" & wait $!; rc=$?
assert_eq "exit 124" "124" "$rc"
assert_eq "it got the signal asked for, though started in the background" "got INT" "$(cat "$TMP/slow" 2>/dev/null)"
[[ $((SECONDS - start)) -lt 8 ]] && pass "and was not waited for" || fail "and was not waited for" "under 8 s" "$((SECONDS - start)) s"
gc="$(cat "$TMP/slow.grandchild")"
for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$gc" 2>/dev/null || break; sleep 0.2; done
kill -0 "$gc" 2>/dev/null && { fail "what it started is stopped too" "gone" "pid $gc still runs"; kill "$gc"; } || pass "what it started is stopped too"

echo "== a command that ignores the signal =="
start=$SECONDS
( "$T" --signal=SIGINT --kill-after=1 1 perl -e '$SIG{INT} = "IGNORE"; sleep 47' ) 2>/dev/null; rc=$?
assert_eq "is killed after the grace time: 137" "137" "$rc"
[[ $((SECONDS - start)) -lt 12 ]] && pass "within seconds" || fail "within seconds" "under 12 s" "$((SECONDS - start)) s"

echo "== a form it does not know is refused, not guessed =="
"$T" --foreground 5 true 2>/dev/null; assert_eq "an unknown option is 125" "125" "$?"
"$T" 5m true 2>/dev/null; assert_eq "a duration that is not seconds is 125" "125" "$?"
"$T" --signal=NOPE 5 true 2>/dev/null; assert_eq "an unknown signal is 125" "125" "$?"

echo "== who gets it =="
mkdir -p "$TMP/real" "$TMP/none"
printf '#!/bin/sh\necho real\n' > "$TMP/real/timeout"; chmod +x "$TMP/real/timeout"
found() { env PATH="$1" "$BASH" -c '. "$0/timeout-fallback.sh"; timeout_fallback_path; type -P timeout' "$DIR"; }
assert_eq "a host with a timeout keeps its own" "$TMP/real/timeout" "$(found "$TMP/real:$TMP/none")"
assert_eq "a host without one gets the stand-in" "$T" "$(found "$TMP/none")"

echo "== every driver calls it in the one form the stand-in takes =="
uses="$(cd "$REPO" && grep -nE '(^|[^-_.A-Za-z"$])timeout +[-0-9"$]' replaydata/agents/*/driver*.sh | grep -vE '^[^:]+_test\.sh:|^[^:]+:[0-9]+:[[:space:]]*#')"
n="$(grep -c . <<<"$uses")"
[[ "$n" -ge 5 ]] && pass "the search finds the calls ($n)" || fail "the search finds the calls" "at least 5" "$n"
odd="$(grep -vE 'timeout --signal=SIG[A-Z]+ --kill-after=[0-9]+ "\$[A-Za-z_]+" \\$' <<<"$uses")"
assert_eq "no driver uses another form" "" "$odd"

if [[ $fails -gt 0 ]]; then echo "timeout-fallback_test: $fails FAILED"; exit 1; fi
echo "timeout-fallback_test: ALL PASS"
