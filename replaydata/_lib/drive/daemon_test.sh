#!/usr/bin/env bash
# daemon_test.sh — unit tests for replaydata/_lib/drive/daemon.sh (#2225): the
# rig's live view of its own daemon. Plain bash, no framework; run directly or
# via tools/onboarding-factory/scripts/smoke-test.sh.
#
# curl is a stub on PATH that answers from a numbered sequence of canned
# snapshots (the last one repeats), so "the daemon changed its mind" and "the
# daemon never got there" are both observable without a daemon. The stub also
# counts its calls, so a refusal is shown to happen BEFORE any request rather
# than assumed to.
#
# parent-ready_test.sh (deepseek-harness) is the lock on the behaviour lifted
# from dsh_await_parent_ready — its address matrix, its first-match rule and its
# messages. This file covers only what the generalised function adds, so the
# two do not repeat each other.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=daemon.sh
source "$DIR/daemon.sh"

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }

command -v jq >/dev/null 2>&1 || { echo "daemon_test: jq is required and not on PATH — this test cannot run" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
STUBS="$TMP/stubs"
mkdir -p "$STUBS"
# The stub prints response N on call N (1-based), repeating the last one, and
# exits with the code in $FAKE_CURL_DIR/rc when that file exists.
cat > "$STUBS/curl" <<'STUB'
#!/usr/bin/env bash
n=$(( $(cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE_CURL_DIR/calls"
[[ -f "$FAKE_CURL_DIR/rc" ]] && exit "$(cat "$FAKE_CURL_DIR/rc")"
f="$FAKE_CURL_DIR/$n.json"
[[ -f "$f" ]] || f="$FAKE_CURL_DIR/last.json"
cat "$f"
STUB
chmod +x "$STUBS/curl"

ID='session-2225-aaaa'
snap() { # <state> — a snapshot listing $ID in <state>
  printf '{"groups":[{"agents":[{"session_id":"%s","state":"%s"}]}]}' "$ID" "$1"
}

# fake_daemon <name> <response>... — a fresh stub directory, one file per call
fake_daemon() {
  local name="$1" i=0 r
  shift
  FAKE_CURL_DIR="$TMP/$name"
  mkdir -p "$FAKE_CURL_DIR"
  for r in "$@"; do
    i=$((i + 1))
    printf '%s' "$r" > "$FAKE_CURL_DIR/$i.json"
    printf '%s' "$r" > "$FAKE_CURL_DIR/last.json"
  done
  export FAKE_CURL_DIR
}

calls() { cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0; }

# run_wait <bind> <state> <deadline-offset-s> — sets OUT, RC and TOOK (seconds)
run_wait() {
  local bind="$1" want="$2" offset="$3" t0
  t0=$(date +%s)
  OUT="$(PATH="$STUBS:$PATH" wait_daemon_state "$bind" "$ID" "$want" "$(( t0 + offset ))" 2>&1)"
  RC=$?
  TOOK=$(( $(date +%s) - t0 ))
}

echo "== the state is reached =="
fake_daemon reached "$(snap working)" "$(snap working)" "$(snap ready)"
run_wait 127.0.0.1:9999 ready 10
if [[ $RC -eq 0 ]]; then pass "exit 0 once the session reaches the wanted state"; else fail "reached" "rc=$RC out=$OUT"; fi
if [[ "$(calls)" -ge 3 ]]; then pass "it polled until the state changed (calls=$(calls))"; else fail "polled" "calls=$(calls)"; fi

echo "== the deadline passes =="
fake_daemon timeout "$(snap working)" "$(snap waiting)"
run_wait 127.0.0.1:9999 ready 1
if [[ $RC -eq 4 ]]; then pass "a timeout returns 4"; else fail "timeout rc" "want 4, rc=$RC out=$OUT"; fi
if [[ "$OUT" == *'remained waiting'* ]]; then pass "the message names the LAST state seen"; else fail "last state" "$OUT"; fi
if [[ "$OUT" == *'wanted ready'* ]]; then pass "the message names the wanted state"; else fail "wanted state" "$OUT"; fi
if [[ "$OUT" =~ waited\ ([0-9]+)s ]] && [[ "${BASH_REMATCH[1]}" -ge 1 ]]; then
  pass "the message carries the elapsed time (${BASH_REMATCH[1]}s)"
else
  fail "elapsed time" "$OUT"
fi

echo "== the session never appears =="
fake_daemon absent '{"groups":[]}'
run_wait 127.0.0.1:9999 ready 0
if [[ $RC -eq 4 && "$OUT" == *'was absent from daemon snapshot'* && "$OUT" == *'never listed'* ]]; then
  pass "an absent session times out as 4 and says it was never listed"
else
  fail "absent" "rc=$RC out=$OUT"
fi
if [[ "$OUT" =~ waited\ [0-9]+s ]]; then pass "the absent message carries the elapsed time"; else fail "absent elapsed" "$OUT"; fi

echo "== an unparsable snapshot is its own failure =="
fake_daemon unparsable '{not json}'
run_wait 127.0.0.1:9999 ready 5
if [[ $RC -eq 3 && "$OUT" == *'snapshot was malformed'* ]]; then pass "an unparsable snapshot returns 3"; else fail "unparsable" "rc=$RC out=$OUT"; fi
if [[ $TOOK -lt 3 ]]; then pass "it fails at once instead of waiting out the deadline (${TOOK}s)"; else fail "unparsable waited" "${TOOK}s"; fi

echo "== an unreadable daemon is its own failure =="
fake_daemon unreadable "$(snap ready)"
echo 7 > "$FAKE_CURL_DIR/rc"
run_wait 127.0.0.1:9999 ready 5
if [[ $RC -eq 2 && "$OUT" == *'could not read daemon session snapshot'* ]]; then pass "an unreadable daemon returns 2"; else fail "unreadable" "rc=$RC out=$OUT"; fi

echo "== refusals happen before any request =="
fake_daemon noaddr "$(snap ready)"
run_wait "" ready 5
if [[ $RC -eq 1 && "$OUT" == *'no daemon address'* && "$(calls)" -eq 0 ]]; then
  pass "an empty address is refused, and curl never ran"
else
  fail "empty address" "rc=$RC calls=$(calls) out=$OUT"
fi
fake_daemon badstate "$(snap ready)"
run_wait 127.0.0.1:9999 finished 5
if [[ $RC -eq 1 && "$OUT" == *'not a session state'* && "$(calls)" -eq 0 ]]; then
  pass "a wanted state outside the vocabulary is refused, and curl never ran"
else
  fail "bad wanted state" "rc=$RC calls=$(calls) out=$OUT"
fi

echo
if [[ $fails -eq 0 ]]; then
  echo "daemon_test: ALL PASS"
else
  echo "daemon_test: $fails FAILED" >&2
  exit 1
fi
