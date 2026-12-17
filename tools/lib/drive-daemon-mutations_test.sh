#!/usr/bin/env bash
# drive-daemon-mutations_test.sh — committed mutation fixtures for issue #2225:
# the recording rig's live view of its own daemon (replaydata/_lib/drive/
# daemon.sh, capture-session-updates.mjs, the deepseek-harness adopter,
# tools/onboarding-factory/scripts/lib/daemon-visibility.sh and the two
# runners' call order).
#
# Everything here is ADDED by #2225, so there is no "before the fix" to run
# red: each mutation below removes one rule and requires the bash test that
# guards it to go red with the named message.
#
#   1. wait_daemon_state's timeout returns 0 → the deadline case reads as
#      reached (daemon_test.sh)
#   2. the discovery scan counts a proc- placeholder as the session → the
#      presession is reported as the discovery (daemon-visibility_test.sh,
#      like every row but 1, 7 and 8)
#   3. the slow-discovery warning never fires → no "discovery took Ns,
#      expected <Xs" past the threshold
#   4. the capture writes the bare frame again → no line carries recv_ms
#   5. the capture ignores its owner shell going away → an orphaned capture
#      stays attached to the daemon (the --attach path)
#   6. ui-updates.jsonl joins promote-recording.sh's allow-list → the
#      every-run capture, with every session's paths, would be promoted
#   7. the deepseek driver falls back to 127.0.0.1:7837 again → a run with no
#      daemon address starts the capture anyway
#      (deepseek-harness/driver-interactive_test.sh)
#   8. the deepseek driver stages the stamped line instead of the bare frame →
#      session_updates.jsonl changes shape under committed recordings
#   9. stop_discovery_watch reaps the killed watch without `|| true` → under
#      run-cell.sh's `set -euo pipefail` the rig aborts after the driver and
#      before its manifest (daemon-visibility_test.sh's composition section;
#      the not-seen case, where the watch is still running when it is killed —
#      a watch that found its session has already exited 0)
#  10. run-cell-multi.sh loses its stop_ui_capture → the capture stays attached
#      through the drain and the STAGED manifest has no ui_capture (the order
#      pin over run-cell-multi.sh)
#  11. stop_discovery_watch no longer looks up the id the driver reported → a
#      headless codex or pi cell, whose agent picks its own id, reads
#      not_seen
#  12. every proc- row is a placeholder again, transcript or not → an aider
#      cell, whose session keeps its proc-<PID> id, is never discovered
#  13. the capture re-serialises a frame that holds a raw CR or LF → a number
#      wider than a double is rounded (the code before the simplify pass)
#  14. daemon_capture_start no longer tells a node without WebSocket (the
#      script's exit 3) from a capture that never opened → an old node reads
#      as a timeout rather than a refusal that names it
#
# As run on 2026-12-17, all fourteen went red and the whole file took 100 s
# (`bash tools/lib/drive-daemon-mutations_test.sh`, timed with date +%s on the
# Factory build host). Per-row times were not measured.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="drive-daemon-mutations"

for tool in git jq node; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $tool not found" >&2
    exit 1
  fi
done

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

DAEMON="replaydata/_lib/drive/daemon.sh"
CAPTURE="replaydata/_lib/drive/capture-session-updates.mjs"
VISIBILITY="tools/onboarding-factory/scripts/lib/daemon-visibility.sh"
PROMOTE="tools/promote-recording.sh"
DSH_DRIVER="replaydata/agents/deepseek-harness/driver-interactive.sh"
DAEMON_TEST="replaydata/_lib/drive/daemon_test.sh"
VISIBILITY_TEST="tools/onboarding-factory/scripts/lib/daemon-visibility_test.sh"
DSH_TEST="replaydata/agents/deepseek-harness/driver-interactive_test.sh"

# assert_bash_test_goes_red <label> <file> <anchor> <replacement> <test> <want>
#
# Applies one mutation and requires the named bash test to FAIL under it with
# <want> in its output — an assertion naming the rule, not a syntax error.
assert_bash_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test="$5" want="$6"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "bash '$test' 2>&1; echo TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      rule's source moved and this fixture needs updating; it does NOT mean the"
    echo "      rule is fine."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if grep -q 'TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — $test stayed GREEN under the mutation, so it does not guard the rule."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if grep -qE 'syntax error|unexpected EOF|command not found|unbound variable|SyntaxError' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the SCRIPT rather than the rule."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — $test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  echo "ok  $label"
  return 0
}

# ── 1. the timeout reads as reached ──
assert_bash_test_goes_red \
  "wait_daemon_state's timeout returning 0" \
  "$DAEMON" \
  '  return 4' \
  '  return 0' \
  "$DAEMON_TEST" \
  "FAIL: timeout rc — want 4, rc=0"

# ── 2. a proc- placeholder counts as the session ──
assert_bash_test_goes_red \
  "the discovery scan counting a proc- placeholder" \
  "$VISIBILITY" \
  '| ($rows | map(select(placeholder | not))) as $real' \
  '| ($rows) as $real' \
  "$VISIBILITY_TEST" \
  "FAIL: found"

# ── 3. the slow-discovery warning never fires ──
assert_bash_test_goes_red \
  "the slow-discovery warning never firing" \
  "$VISIBILITY" \
  'if (( ms > warn_s * 1000 )); then' \
  'if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: warning"

# ── 4. the capture writes the bare frame ──
assert_bash_test_goes_red \
  "the capture dropping recv_ms" \
  "$CAPTURE" \
  'return `{"recv_ms":${recv},"frame":${text.replace(/[\r\n]/g, " ")}}`;' \
  'return text;' \
  "$VISIBILITY_TEST" \
  "FAIL: recv_ms"

# ── 5. the capture outlives its parent ──
assert_bash_test_goes_red \
  "the capture ignoring its owner going away" \
  "$CAPTURE" \
  'if (ownerGone()) stop();' \
  'if (false) stop();' \
  "$VISIBILITY_TEST" \
  "FAIL: orphan"

# ── 6. the every-run capture is promoted ──
assert_bash_test_goes_red \
  "ui-updates.jsonl on the promote allow-list" \
  "$PROMOTE" \
  '  for f in events.jsonl session_updates.jsonl transcript.jsonl' \
  '  for f in events.jsonl session_updates.jsonl ui-updates.jsonl transcript.jsonl' \
  "$VISIBILITY_TEST" \
  "FAIL: allow-list — ui-updates.jsonl is on the promote allow-list"

# ── 7. the deepseek driver's 7837 fallback is back ──
assert_bash_test_goes_red \
  "the deepseek capture falling back to 127.0.0.1:7837" \
  "$DSH_DRIVER" \
  'daemon_capture_start "${IRRLICHT_BIND_ADDR:-}"' \
  'daemon_capture_start "${IRRLICHT_BIND_ADDR:-127.0.0.1:7837}"' \
  "$DSH_TEST" \
  "capture without an address started node"

# ── 8. the deepseek driver stages stamped lines ──
assert_bash_test_goes_red \
  "the deepseek driver staging the stamped line" \
  "$DSH_DRIVER" \
  "'.frame | select(.type == \"session_updated\" and .session.session_id == \$id)'" \
  "'select(.frame.type == \"session_updated\" and .frame.session.session_id == \$id)'" \
  "$DSH_TEST" \
  "case=run_capture_matching_frame"

# ── 9. the rig aborts on the reaped watch ──
assert_bash_test_goes_red \
  "stop_discovery_watch's wait aborting a set -e rig" \
  "$VISIBILITY" \
  '    wait "$DISCOVERY_WATCH_PID" 2>/dev/null || true' \
  '    wait "$DISCOVERY_WATCH_PID" 2>/dev/null' \
  "$VISIBILITY_TEST" \
  "FAIL: compose early — rc=143"

# ── 10. run-cell-multi.sh drops its capture stop ──
assert_bash_test_goes_red \
  "run-cell-multi.sh without its stop_ui_capture" \
  "tools/onboarding-factory/scripts/run-cell-multi.sh" \
  $'\nstop_ui_capture\n' \
  $'\n: stop_ui_capture deleted\n' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell-multi.sh)"

# ── 11. the after-run lookup by reported id is gone ──
assert_bash_test_goes_red \
  "stop_discovery_watch ignoring the reported id" \
  "$VISIBILITY" \
  '.session_id == $actual) | . + {by: "actual_id"})' \
  '.session_id == $actual and false) | . + {by: "actual_id"})' \
  "$VISIBILITY_TEST" \
  "FAIL: after-run — "

# ── 12. aider's proc- session is a placeholder again ──
assert_bash_test_goes_red \
  "every proc- row counting as a placeholder" \
  "$VISIBILITY" \
  'def placeholder: (.session_id | startswith("proc-")) and ((.transcript_path? // "") == "");' \
  'def placeholder: (.session_id | startswith("proc-"));' \
  "$VISIBILITY_TEST" \
  "FAIL: aider — "

# ── 13. a multi-line frame is re-serialised ──
assert_bash_test_goes_red \
  "the capture re-serialising a frame with a raw newline" \
  "$CAPTURE" \
  'return `{"recv_ms":${recv},"frame":${text.replace(/[\r\n]/g, " ")}}`;' \
  'if (!/[\r\n]/.test(text)) return `{"recv_ms":${recv},"frame":${text}}`; return JSON.stringify({ recv_ms: recv, frame: JSON.parse(text) });' \
  "$VISIBILITY_TEST" \
  "FAIL: multi-line frame"

# ── 14. an old node reads as a capture timeout ──
assert_bash_test_goes_red \
  "daemon_capture_start not refusing a node without WebSocket" \
  "$DAEMON" \
  '      if [[ $rc -eq 3 ]]; then' \
  '      if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: capture start on an old node"

echo
if [[ $fails -eq 0 ]]; then
  echo "$NAME: ALL PASS"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
