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
#      headless codex cell, whose daemon id is the thread id its driver
#      reports, reads not_seen (pi's daemon id differs: row 15)
#  12. every proc- row is a placeholder again, transcript or not → an aider
#      cell, whose session keeps its proc-<PID> id, is never discovered
#  13. the capture re-serialises a frame that holds a raw CR or LF → a number
#      wider than a double is rounded (the code before the simplify pass)
#  14. daemon_capture_start no longer tells a node without WebSocket (the
#      script's exit 3) from a capture that never opened → an old node reads
#      as a timeout rather than a refusal that names it
#  15. stop_discovery_watch no longer looks up the transcript path the driver
#      reported → a headless pi cell (daemon id <ts>_<uuid>, reported id the
#      bare uuid) reads not_seen
#  16. a watch that never read a snapshot reads not_seen again → "could not
#      look" and "was not listed" print the same
#  17. run-cell.sh's write_error_manifest stops the observers AFTER its jq
#      write → every ERROR manifest drops ui_capture and discovery (the stops'
#      order inside the function; the anchor is derived from the file, below)
#  18. the same move in run-cell-multi.sh's write_error_manifest
#  19. the discovery watch ignores its owner shell going away → an orphaned
#      watch polls the daemon for ever (the --attach path)
#  20. daemon_capture_start no longer stops a capture still waiting at the
#      timeout → it stays attached to a daemon that never upgraded
#  21. the capture script loses its WebSocket guard → a node without one
#      passes the preflight (run through a real node with
#      --no-experimental-websocket, not a stub)
#  22. the capture script exits 1, not 3, without a WebSocket → the start
#      cannot tell an old node from a capture that failed
#  23. run-cell.sh loses `ui_capture_preflight || exit 1` → an old node is
#      found out after the daemon is spawned and the hooks installed
#  24. run-cell.sh's write_error_manifest loses its stop_discovery_watch
#  25. run-cell.sh's write_error_manifest loses its stop_ui_capture
#  26. run-cell-multi.sh's write_error_manifest loses its stop_ui_capture
#  27. the discovery scan drops the preferred-id clause → a headless
#      claudecode cell, found live only by that id, is never found live
#  28. the at-stop warning for a session matched after the run never fires
#  29. IRRLICHT_ONBOARD_DISCOVERY_POLL_S goes unvalidated again → a bad value
#      polls the daemon back to back
#  30. the scan writes an empty adapter as nothing → a tab-split read moves
#      the transcript path into the adapter field, and a session listed with
#      no adapter is never found by its path
#  31. DV_SECTIONS names a section with no block (not a rule removed: the
#      drift the selector's guard is for) → selected alone, the run must fail
#      with "ran no assertion" rather than pass having checked nothing
#  32. an unknown DAEMON_VISIBILITY_ONLY (an input, no source mutation) must
#      be refused with exit 2
#  33. run-cell.sh no longer registers stop_visibility_on_exit with the
#      bundle's EXIT handler → a signalled run's bundle (the mock case) logs
#      the websocket error of a capture left attached through the daemon drain
#  34. run-cell-multi.sh no longer registers it → a TERMed multi run's bundle
#      (the multiterm case) logs the same websocket error
#  35. the teardown returns non-zero → the handler would count it against
#      the run
#  36. run-cell-bundle_test.sh under a node without WebSocket (an input, no
#      source mutation) must refuse with exit 2 rather than run its cases
#  37. the teardown no longer sends its stderr to stdout → its warnings reach
#      the caller's stderr, a dead pipe under `… 2>&1 | head`
#  38. run-cell.sh registers stop_visibility_on_exit after the spawn again (the
#      order 28168b518 shipped) → the order section names the moved call
#  39. the same move in run-cell-multi.sh
#  40. that move with the EXIT trap cleared before the registration → the
#      refused registration exits 5 with the record daemon still running, and
#      run-cell-bundle_test.sh's sweep (the replay case) names it
#  41. the same in run-cell-multi.sh (the multiterm case)
#  42. the deepseek driver never sources contracts.sh → its handler has no fault
#      reason to write (#2352, replaydata/_lib/drive/drive-lib_test.sh)
#
# Each daemon-visibility_test.sh row runs only the section holding its
# assertion (DAEMON_VISIBILITY_ONLY, the last argument of the row), and each
# run-cell-bundle_test.sh row only the case that can print its line
# (RUN_BUNDLE_E2E_ONLY). As run on 2026-12-20 on the Factory build host (load
# average about 3.5), all forty-one went red (rows 1–31, 33–35 and 37–41 under
# their mutation, checks 32 and 36 under their input) and the whole file took
# 82 s under /bin/bash 3.2.57 and 82 s under Homebrew bash 5.3.20
# (`MUTATION_FIXTURES_STRICT=1 bash tools/lib/drive-daemon-mutations_test.sh`,
# timed with date +%s; for 5.3 a `bash` symlink to it first on PATH). Earlier
# figures, same command: thirty-seven rows took 104 s and 108 s on 2026-12-17,
# when rows 33 and 34 still ran all eight bundle cases, and twenty-nine rows
# took 426 s and 375 s when every row ran the whole test. Per-row times were
# not measured.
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
DRIVE_LIB_TEST="replaydata/_lib/drive/drive-lib_test.sh"
BUNDLE_TEST="tools/onboarding-factory/scripts/lib/run-cell-bundle_test.sh"

quote_output() { sed 's/^/      | /'; return 0; }

# assert_bash_test_goes_red <label> <file> <anchor> <replacement> <test> <want> [section]
#
# Applies one mutation and requires the named bash test to FAIL under it with
# <want> in its output — an assertion naming the rule, not a syntax error.
# [section] is daemon-visibility_test.sh's DAEMON_VISIBILITY_ONLY: that test
# runs its setup and only the section holding <want>'s assertion. Empty runs
# the whole test (the other tests ignore the variable).
assert_bash_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test="$5" want="$6" only="${7:-}"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    env DAEMON_VISIBILITY_ONLY="$only" bash -c "bash '$test' 2>&1; echo TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      rule's source moved and this fixture needs updating; it does NOT mean the"
    echo "      rule is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -q 'TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — $test stayed GREEN under the mutation, so it does not guard the rule."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -qE 'syntax error|unexpected EOF|command not found|unbound variable|SyntaxError' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the SCRIPT rather than the rule."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — $test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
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
  "FAIL: found" \
  discovery

# ── 3. the slow-discovery warning never fires ──
assert_bash_test_goes_red \
  "the slow-discovery warning never firing" \
  "$VISIBILITY" \
  'if (( ms > warn_s * 1000 )); then' \
  'if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: warning" \
  discovery

# ── 4. the capture writes the bare frame ──
assert_bash_test_goes_red \
  "the capture dropping recv_ms" \
  "$CAPTURE" \
  'return `{"recv_ms":${recv},"frame":${text.replace(/[\r\n]/g, " ")}}`;' \
  'return text;' \
  "$VISIBILITY_TEST" \
  "FAIL: recv_ms" \
  capture

# ── 5. the capture outlives its parent ──
assert_bash_test_goes_red \
  "the capture ignoring its owner going away" \
  "$CAPTURE" \
  'if (ownerGone()) stop();' \
  'if (false) stop();' \
  "$VISIBILITY_TEST" \
  "FAIL: orphan" \
  capture

# ── 6. the every-run capture is promoted ──
assert_bash_test_goes_red \
  "ui-updates.jsonl on the promote allow-list" \
  "$PROMOTE" \
  '  for f in events.jsonl session_updates.jsonl transcript.jsonl' \
  '  for f in events.jsonl session_updates.jsonl ui-updates.jsonl transcript.jsonl' \
  "$VISIBILITY_TEST" \
  "FAIL: allow-list — ui-updates.jsonl is on the promote allow-list" \
  promote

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
  "FAIL: compose early — rc=143" \
  compose

# ── 10. run-cell-multi.sh drops its capture stop ──
assert_bash_test_goes_red \
  "run-cell-multi.sh without its stop_ui_capture" \
  "tools/onboarding-factory/scripts/run-cell-multi.sh" \
  $'\nstop_ui_capture\n' \
  $'\n: stop_ui_capture deleted\n' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell-multi.sh)" \
  order

# ── 11. the after-run lookup by reported id is gone ──
assert_bash_test_goes_red \
  "stop_discovery_watch ignoring the reported id" \
  "$VISIBILITY" \
  '.session_id == $actual) | . + {by: "actual_id"})' \
  '.session_id == $actual and false) | . + {by: "actual_id"})' \
  "$VISIBILITY_TEST" \
  "FAIL: after-run — " \
  headless

# ── 12. aider's proc- session is a placeholder again ──
assert_bash_test_goes_red \
  "every proc- row counting as a placeholder" \
  "$VISIBILITY" \
  'def placeholder: (.session_id | startswith("proc-")) and ((.transcript_path? // "") == "");' \
  'def placeholder: (.session_id | startswith("proc-"));' \
  "$VISIBILITY_TEST" \
  "FAIL: aider — " \
  discovery

# ── 13. a multi-line frame is re-serialised ──
assert_bash_test_goes_red \
  "the capture re-serialising a frame with a raw newline" \
  "$CAPTURE" \
  'return `{"recv_ms":${recv},"frame":${text.replace(/[\r\n]/g, " ")}}`;' \
  'if (!/[\r\n]/.test(text)) return `{"recv_ms":${recv},"frame":${text}}`; return JSON.stringify({ recv_ms: recv, frame: JSON.parse(text) });' \
  "$VISIBILITY_TEST" \
  "FAIL: multi-line frame" \
  capture

# ── 14. an old node reads as a capture timeout ──
assert_bash_test_goes_red \
  "daemon_capture_start not refusing a node without WebSocket" \
  "$DAEMON" \
  '    if [[ $rc -eq 3 ]]; then' \
  '    if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: capture start on an old node" \
  refusal

# ── 15. the after-run lookup by transcript path is gone ──
assert_bash_test_goes_red \
  "stop_discovery_watch ignoring the reported transcript path" \
  "$VISIBILITY" \
  'select($transcript != "" and .transcript_path == $transcript)' \
  'select($transcript != "" and .transcript_path == $transcript and false)' \
  "$VISIBILITY_TEST" \
  "FAIL: pi after-run — " \
  headless

# ── 16. a watch that never polled reads not_seen ──
assert_bash_test_goes_red \
  "an unpolled watch reading not_seen" \
  "$VISIBILITY" \
  '(if $s then "seen" elif $polls > 0 then "not_seen" else "unpolled" end)' \
  '(if $s then "seen" else "not_seen" end)' \
  "$VISIBILITY_TEST" \
  "FAIL: unpolled — " \
  unpolled

# ── 17, 18. the stops move after the manifest write ──
# A whole-function anchor typed by hand would be twenty lines of jq; this
# derives it from the file as it stands instead: WEM_ANCHOR is the runner's
# write_error_manifest from its first `  stop_` line through the
# `    > "$MANIFEST"` write, WEM_MOVED the same text with the stop lines moved
# after that write. A shape that is not found leaves WEM_ANCHOR without the
# write, and the row fails loudly rather than mutating nothing.
wem_move() {
  local body
  body="$(sed -n '/^write_error_manifest() {/,/^}/p' "$REPO_ROOT/$1" | sed -n '/^  stop_/,/^    > "\$MANIFEST"$/p')"
  WEM_ANCHOR="$body"
  WEM_MOVED="$(grep -v '^  stop_' <<<"$body")"$'\n'"$(grep '^  stop_' <<<"$body")"
}
for runner in run-cell.sh run-cell-multi.sh; do
  wem_move "tools/onboarding-factory/scripts/$runner"
  if [[ "$WEM_ANCHOR" != *'    > "$MANIFEST"' || "$(grep -c '^  stop_' <<<"$WEM_ANCHOR")" -lt 1 ]]; then
    echo "FAIL: $runner's write_error_manifest stopping after the write — could not derive the anchor (stop lines"
    echo "      through the manifest write) from $runner; the row did NOT run."
    fails=$((fails + 1))
    continue
  fi
  assert_bash_test_goes_red \
    "$runner's write_error_manifest stopping the observers after the write" \
    "tools/onboarding-factory/scripts/$runner" \
    "$WEM_ANCHOR" \
    "$WEM_MOVED" \
    "$VISIBILITY_TEST" \
    "FAIL: rig order ($runner write_error_manifest)" \
    order
done

# ── 19. the watch outlives its owner ──
assert_bash_test_goes_red \
  "the discovery watch ignoring its owner going away" \
  "$VISIBILITY" \
  '  while kill -0 "$owner" 2>/dev/null; do' \
  '  while true; do' \
  "$VISIBILITY_TEST" \
  "FAIL: watch orphan — watch pid" \
  watch-orphan

# ── 20. a capture still waiting at the timeout is left running ──
assert_bash_test_goes_red \
  "daemon_capture_start leaving a timed-out capture attached" \
  "$DAEMON" \
  '      daemon_capture_stop "$DAEMON_CAPTURE_PID" || true' \
  '      : daemon_capture_stop skipped' \
  "$VISIBILITY_TEST" \
  "FAIL: alive-timeout stop — capture pid" \
  hang

# ── 21. the capture script has no WebSocket guard ──
assert_bash_test_goes_red \
  "the capture script without its WebSocket guard" \
  "$CAPTURE" \
  'if (typeof WebSocket !== "function") {' \
  'if (false) {' \
  "$VISIBILITY_TEST" \
  "FAIL: old node — a node without WebSocket was accepted" \
  preflight

# ── 22. the capture script's exit-3 contract is broken ──
assert_bash_test_goes_red \
  "the capture script exiting 1 rather than 3 without a WebSocket" \
  "$CAPTURE" \
  '  process.exit(3);' \
  '  process.exit(1);' \
  "$VISIBILITY_TEST" \
  "FAIL: capture start on an old node" \
  refusal

# ── 23. run-cell.sh no longer preflights node ──
assert_bash_test_goes_red \
  "run-cell.sh without ui_capture_preflight" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  $'\nui_capture_preflight || exit 1\n' \
  $'\n: ui_capture_preflight deleted\n' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell.sh) — " \
  order

# ── 24, 25. run-cell.sh's write_error_manifest drops a stop ──
assert_bash_test_goes_red \
  "run-cell.sh's write_error_manifest without stop_discovery_watch" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  '  stop_discovery_watch "${ACTUAL_UUID:-}" "${TRANSCRIPT:-}"' \
  '  : stop_discovery_watch deleted' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell.sh write_error_manifest)" \
  order
assert_bash_test_goes_red \
  "run-cell.sh's write_error_manifest without stop_ui_capture" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  $'"${TRANSCRIPT:-}"\n  stop_ui_capture\n' \
  $'"${TRANSCRIPT:-}"\n  : stop_ui_capture deleted\n' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell.sh write_error_manifest)" \
  order

# ── 26. run-cell-multi.sh's write_error_manifest drops its stop ──
assert_bash_test_goes_red \
  "run-cell-multi.sh's write_error_manifest without stop_ui_capture" \
  "tools/onboarding-factory/scripts/run-cell-multi.sh" \
  '  stop_ui_capture   # #2225: graded into this manifest; a no-op unless running' \
  '  : stop_ui_capture deleted' \
  "$VISIBILITY_TEST" \
  "FAIL: rig order (run-cell-multi.sh write_error_manifest)" \
  order

# ── 27. the scan ignores the preferred id ──
assert_bash_test_goes_red \
  "the discovery scan without its preferred-id clause" \
  "$VISIBILITY" \
  'select(($id != "" and .session_id == $id) or under)' \
  'select(under)' \
  "$VISIBILITY_TEST" \
  "FAIL: id match" \
  scan

# ── 28. the after-run warning never fires ──
assert_bash_test_goes_red \
  "the at-stop warning for an after-run match never firing" \
  "$VISIBILITY" \
  '  if (( ms > DISCOVERY_WARN_S * 1000 )); then' \
  '  if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: after-run warning" \
  headless

# ── 29. the poll interval goes unvalidated ──
assert_bash_test_goes_red \
  "IRRLICHT_ONBOARD_DISCOVERY_POLL_S used unvalidated" \
  "$VISIBILITY" \
  '  if [[ ! "$poll" =~ $poll_re || ! "$poll" =~ [1-9] ]]; then' \
  '  if false; then' \
  "$VISIBILITY_TEST" \
  "FAIL: poll interval abc" \
  poll

# ── 30. the scan leaves an empty adapter or path empty ──
assert_bash_test_goes_red \
  "the scan writing an empty adapter or path as nothing" \
  "$VISIBILITY" \
  'def dash: if . == null or . == "" then "-" else tostring end;' \
  'def dash: if . == null then "" else tostring end;' \
  "$VISIBILITY_TEST" \
  "FAIL: no-adapter after-run" \
  headless

# ── 31. the section list names a section that has no block ──
# Not a rule removed: the drift the selector's no-assertion guard exists for.
# Selected alone, the name runs nothing, and the guard must fail the run.
assert_bash_test_goes_red \
  "DAEMON_VISIBILITY_ONLY naming a section with no block" \
  "$VISIBILITY_TEST" \
  'DV_SECTIONS="capture refusal hang ' \
  'DV_SECTIONS="ghost capture refusal hang ' \
  "$VISIBILITY_TEST" \
  "FAIL: section ghost — ran no assertion" \
  ghost

# ── 32. the selector refuses a name it does not know ──
# No source mutation either: the input the refusal exists for, run as is.
unknown_out="$(cd "$REPO_ROOT" && env DAEMON_VISIBILITY_ONLY=no-such-section bash "$VISIBILITY_TEST" 2>&1)"
unknown_rc=$?
if [[ $unknown_rc -eq 2 && "$unknown_out" == *"unknown DAEMON_VISIBILITY_ONLY='no-such-section'"* ]]; then
  echo "ok  DAEMON_VISIBILITY_ONLY refusing a name it does not know"
else
  echo "FAIL: DAEMON_VISIBILITY_ONLY refusing a name it does not know — rc=$unknown_rc (want 2)"
  echo "$unknown_out" | tail -n 5 | quote_output
  fails=$((fails + 1))
fi

# ── 33. run-cell.sh no longer registers the observers' teardown ──
# The bundle's EXIT handler then drains the daemon with the capture attached:
# the signalled (mock) and dead-stdout (deadpipe) bundles log the error. Only
# the mock case runs (the env prefix reaches the test through the helper).
RUN_BUNDLE_E2E_ONLY=mock assert_bash_test_goes_red \
  "run-cell.sh not registering stop_visibility_on_exit" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  'run_bundle_add_teardown stop_visibility_on_exit || {' \
  'true || {' \
  "$BUNDLE_TEST" \
  "FAIL: mock: the handler stopped the capture before the daemon"

# ── 34. run-cell-multi.sh no longer registers it ──
# The bundle test's multiterm case TERMs that runner with its capture attached.
RUN_BUNDLE_E2E_ONLY=multiterm assert_bash_test_goes_red \
  "run-cell-multi.sh not registering stop_visibility_on_exit" \
  "tools/onboarding-factory/scripts/run-cell-multi.sh" \
  'run_bundle_add_teardown stop_visibility_on_exit || {' \
  'true || {' \
  "$BUNDLE_TEST" \
  "FAIL: multiterm: the handler stopped the capture before the daemon"

# ── 35. the teardown's status reaches the handler ──
assert_bash_test_goes_red \
  "stop_visibility_on_exit returning non-zero" \
  "$VISIBILITY" \
  $'  } 2>&1\n  return 0\n}\n' \
  $'  } 2>&1\n  return 1\n}\n' \
  "$VISIBILITY_TEST" \
  "FAIL: exit-stop running" \
  exit-stop

# ── 36. the bundle test refuses a node that cannot run the capture ──
# No source mutation: the input the refusal exists for, a node with no global
# WebSocket (this host's, run with --no-experimental-websocket). Without the
# refusal the prespawn case read as a pass under it (review of e4cbe45f4).
nows_dir="$(mktemp -d)"
printf '#!/usr/bin/env bash\nexec "%s" --no-experimental-websocket "$@"\n' "$(command -v node)" > "$nows_dir/node"
chmod +x "$nows_dir/node"
if "$nows_dir/node" -e 'process.exit(typeof WebSocket === "undefined" ? 0 : 1)' 2>/dev/null; then
  nows_out="$(cd "$REPO_ROOT" && env PATH="$nows_dir:$PATH" RUN_BUNDLE_E2E_ONLY=prespawn bash "$BUNDLE_TEST" 2>&1)"
  nows_rc=$?
  if [[ $nows_rc -eq 2 && "$nows_out" == *"cannot run the websocket capture"* ]]; then
    echo "ok  run-cell-bundle_test.sh refusing a node without WebSocket"
  else
    echo "FAIL: run-cell-bundle_test.sh refusing a node without WebSocket — rc=$nows_rc (want 2)"
    echo "$nows_out" | tail -n 5 | quote_output
    fails=$((fails + 1))
  fi
else
  echo "FAIL: run-cell-bundle_test.sh refusing a node without WebSocket — $(command -v node) --no-experimental-websocket still has a WebSocket, so the check cannot run"
  fails=$((fails + 1))
fi
rm -rf "$nows_dir"

# ── 37. the teardown's warnings go to stderr ──
# Under bash 3.2 a dead stderr keeps them buffered into daemon.shutdown.
assert_bash_test_goes_red \
  "stop_visibility_on_exit writing to stderr" \
  "$VISIBILITY" \
  $'    stop_ui_capture\n  } 2>&1\n' \
  $'    stop_ui_capture\n  }\n' \
  "$VISIBILITY_TEST" \
  "FAIL: exit-stop stderr" \
  exit-stop

# ── 38, 39. the registration moves back after the spawn ──
# Each runner registers stop_visibility_on_exit right after run_bundle_arm.
# Moved back to where 28168b518 had it, right after start_ui_capture (so after
# spawn_record_daemon), the order section goes red. REG_ANCHOR is derived from
# the file as it stands, as in rows 17 and 18: the runner from the registration
# line through its start_ui_capture line. REG_MOVED is the same text with the
# registration block (through its closing `}`) moved after start_ui_capture.
reg_move() {
  local span
  span="$(sed -n '/^run_bundle_add_teardown stop_visibility_on_exit || {$/,/^start_ui_capture /p' "$REPO_ROOT/$1")"
  REG_ANCHOR="$span"
  REG_BLOCK="$(sed -n '/^run_bundle_add_teardown stop_visibility_on_exit || {$/,/^}$/p' <<<"$span")"
  REG_REST="$(sed '/^run_bundle_add_teardown stop_visibility_on_exit || {$/,/^}$/d' <<<"$span")"
  REG_MOVED="$REG_REST"$'\n'"$REG_BLOCK"
}
# reg_derived <runner> — 0 when reg_move found the shape the rows need: a
# registration block ending in `}`, then the spawn, then start_ui_capture.
reg_derived() {
  local nl=$'\n'
  [[ "${REG_BLOCK%%"$nl"*}" == 'run_bundle_add_teardown stop_visibility_on_exit || {' &&
     "$REG_BLOCK" == *"$nl}" && "$REG_ANCHOR" == *spawn_record_daemon* &&
     "${REG_ANCHOR##*"$nl"}" == 'start_ui_capture '* ]]
}
for runner in run-cell.sh run-cell-multi.sh; do
  reg_move "tools/onboarding-factory/scripts/$runner"
  if ! reg_derived; then
    echo "FAIL: $runner registering stop_visibility_on_exit after the spawn — could not derive the anchor"
    echo "      (registration block, spawn_record_daemon, start_ui_capture) from $runner; the row did NOT run."
    fails=$((fails + 1))
    continue
  fi
  assert_bash_test_goes_red \
    "$runner registering stop_visibility_on_exit after the spawn" \
    "tools/onboarding-factory/scripts/$runner" \
    "$REG_ANCHOR" \
    "$REG_MOVED" \
    "$VISIBILITY_TEST" \
    "FAIL: rig order ($runner)" \
    order
done

# ── 40, 41. what that order costs when the registration is refused ──
# The same move, with the EXIT trap cleared just before the registration: the
# handler not armed, which is the only way the registration is refused
# (run-bundle-mutations' row 1 un-arms it in lib/run-bundle.sh instead; one
# mutation here has to carry both). Refused after the spawn, the runner exits
# 5 with the record daemon still running, and run-cell-bundle_test.sh's sweep
# names it. Unmoved, the same refusal comes before the spawn and the sweep
# stays quiet (as run on both bashes, with run-bundle-mutations' row 1 applied).
for row in "run-cell.sh replay" "run-cell-multi.sh multiterm"; do
  runner="${row%% *}" e2e_case="${row#* }"
  reg_move "tools/onboarding-factory/scripts/$runner"
  if ! reg_derived; then
    echo "FAIL: $runner leaving the daemon running after a refused registration — could not derive the anchor"
    echo "      from $runner; the row did NOT run."
    fails=$((fails + 1))
    continue
  fi
  RUN_BUNDLE_E2E_ONLY="$e2e_case" assert_bash_test_goes_red \
    "$runner leaving the record daemon running after a refused registration" \
    "tools/onboarding-factory/scripts/$runner" \
    "$REG_ANCHOR" \
    "$REG_REST"$'\n'"trap - EXIT"$'\n'"$REG_BLOCK" \
    "$BUNDLE_TEST" \
    "FAIL: $e2e_case: the run left no record daemon running"
done

# ── 42. the deepseek driver never sources contracts.sh ──
assert_bash_test_goes_red \
  "the deepseek driver without contracts.sh, which names its fault reason" \
  "$DSH_DRIVER" \
  'source "$_DRIVE_LIB/contracts.sh"' \
  ':' \
  "$DRIVE_LIB_TEST" \
  "FAIL: deepseek-harness: contracts.sh is sourced before the trap"

echo
if [[ $fails -eq 0 ]]; then
  echo "$NAME: ALL PASS"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
