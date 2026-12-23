#!/usr/bin/env bash
# curate-hosted-presession_test.sh — a session run by codex's shared app-server
# is bound to the server's PID, so tools/curate-lifecycle-fixture.sh cannot find
# the TUI's pre-session row by PID (#2233). It must take the rows of the run's own
# cwd instead, and leave every other recording's result as it was.
#
# The events are those of a codex 0.179.0 night (2026-12-23), cut to the fields
# the script reads: the server's PID is 21057, the TUI's 61612.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
CURATE="$DIR/../curate-lifecycle-fixture.sh"
NAME="curate-hosted-presession"
command -v jq >/dev/null || { echo "FAIL: $NAME — jq not found" >&2; exit 1; }
[[ -f "$CURATE" ]] || { echo "FAIL: $NAME — $CURATE is missing" >&2; exit 1; }
TMP="$(mktemp -d)" || exit 1
trap 'rm -rf "$TMP"' EXIT
RUN="$TMP/run/cwd"; mkdir -p "$RUN"
REAL="$(cd "$RUN" && pwd -P)"

fails=0
check() { # <what> <want> <got>
  if [[ "$2" == "$3" ]]; then echo "  PASS: $1"; else
    echo "FAIL: $1: got [$3], want [$2]"; fails=$((fails + 1)); fi
}

seq=0
ev() { # <kind> <session> [<extra json>]
  seq=$((seq + 1))
  local extra="${3:-}"; [[ -n "$extra" ]] || extra='{}'
  jq -nc --argjson seq "$seq" --arg k "$1" --arg s "$2" --argjson x "$extra" \
    '{seq: $seq, ts: "2026-12-23T11:45:42Z", kind: $k, session_id: $s} + $x'
}
row() { # <pid> <cwd> [<adapter>]: a pre-session row appears
  ev transcript_new "proc-$1" "{\"adapter\":\"${3:-codex}\"}"
  ev presession_created "proc-$1" "$(jq -nc --arg c "$2" --arg a "${3:-codex}" '{cwd: $c, adapter: $a}')"
  ev state_transition "proc-$1" '{"new_state":"ready"}'
  ev pid_discovered "proc-$1" "{\"pid\":$1}"
}
handed() { ev presession_removed "proc-$1" '{"reason":"superseded by real session for project"}'; }
session() { # <id> <pid>
  ev transcript_new "$1" '{"adapter":"codex"}'
  ev state_transition "$1" '{"new_state":"working"}'
  ev pid_discovered "$1" "{\"pid\":$2}"
}
# rows <recording> [<extra session ids>]: the proc-<pid> sessions of the result.
rows() {
  local out="$TMP/out"; rm -rf "$out"; echo '{}' > "$TMP/t.jsonl"
  if ! IRRLICHT_RUN_CWD="${CWD-$RUN}" IRRLICHT_EXTRA_SESSION_IDS="${2:-}" \
      bash "$CURATE" -d "$out" "$1" S1 "$TMP/t.jsonl" "${AGENT:-codex}" 2-1_basic-turn > "$TMP/log" 2>&1; then
    echo "curate failed: $(tail -n1 "$TMP/log")"; return 0
  fi
  jq -rs 'map(.session_id | select(startswith("proc-"))) | unique | join(" ")' "$out/${AGENT:-codex}/scenarios/2-1_basic-turn/events.jsonl"
}

{ ev transcript_removed proc-21057 '{"adapter":"codex"}'
  row 500 /elsewhere; row 61612 "$REAL"; row 700 "$REAL" claude-code; row 800 "$REAL"
  session S1 21057; handed 61612; handed 500; handed 700
} > "$TMP/hosted"
check "a hosted session gets the row of its own TUI" "proc-61612" "$(rows "$TMP/hosted")"
check "the server's retraction no longer opens the recording" "transcript_new" \
  "$(jq -rs '.[0].kind' "$TMP/out/codex/scenarios/2-1_basic-turn/events.jsonl")"
AGENT=opencode-v2; check "another agent's recording keeps the PID scan's result" "proc-21057" "$(rows "$TMP/hosted")"; unset AGENT
CWD="" ; check "without a run cwd the result is the PID scan's" "proc-21057" "$(rows "$TMP/hosted")"; unset CWD

{ row 10 "$REAL"; session S1 90; handed 10; row 20 "$REAL-2"; session S2 90; handed 20
  row 30 "${REAL}x"; handed 30
} > "$TMP/slots"
check "a later slot's cwd belongs to the run" "proc-10 proc-20" "$(rows "$TMP/slots" S1,S2)"

{ row 42 "$REAL"; row 43 "$REAL"; session S1 42; handed 42; handed 43; } > "$TMP/plain"
check "a session bound to its own TUI keeps exactly that row" "proc-42" "$(rows "$TMP/plain")"

{ ev state_transition proc-77 '{"new_state":"ready"}'; row 61 "$REAL"; session S1 77; } > "$TMP/shown"
check "a PID row that had a state is kept" "proc-77" "$(rows "$TMP/shown")"

if [[ $fails -gt 0 ]]; then echo "$NAME: $fails FAILED"; exit 1; fi
echo "$NAME: ALL PASS"
