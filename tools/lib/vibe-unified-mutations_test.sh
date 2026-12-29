#!/usr/bin/env bash
# vibe-unified-mutations_test.sh — committed mutation fixtures for issue #2188:
# discovering and parsing Vibe 3.x unified sessions.
#
# The red-first tests in core/adapters/inbound/agents/vibe/ were seen red on a
# base that had no 3.x support at all, which shows the support is needed but
# not that each rule inside it is. #2188 adds rules a base cannot exercise —
# the resolver's non-segment guard, the session-total high-water mark and its
# ledger, the readable first record, the createdAt stamp, the turn end's
# release of an open prompt, the callback-kind allowlist, the discarded
# answer, the vibe-rs process match, the helper-process exclusion (declared
# and used in PID discovery) and the child-store exclusion — so each mutation
# below removes one, and its named test in core/adapters/inbound/agents/vibe/
# must go red. Row 13 is about the detector tests' fixture instead, in
# core/application/services/. The /compact rows cover the rule that a compaction
# is work until its command's receipt.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="vibe-unified-mutations"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running this mutation)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
UNIFIED="core/adapters/inbound/agents/vibe/unified.go"
PARSER="core/adapters/inbound/agents/vibe/parser_unified.go"
ENVELOPE="core/adapters/inbound/agents/vibe/parser_unified_envelope.go"
ENTRIES="core/adapters/inbound/agents/vibe/parser_unified_entries.go"
PROMPTS="core/adapters/inbound/agents/vibe/parser_unified_prompts.go"
LEDGER="core/adapters/inbound/agents/vibe/parser.go"
ADAPTER="core/adapters/inbound/agents/vibe/adapter.go"
PATHRULE="core/pkg/transcript/vibe_cwd.go"
AGENT="core/adapters/inbound/agents/vibe/agent.go"
PID="core/adapters/inbound/agents/vibe/pid.go"
PKG="./core/adapters/inbound/agents/vibe/..."

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" run="$5" want="$6"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $PKG -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      rule's source moved and this fixture needs updating — it does NOT mean the"
    echo "      rule is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the rule does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the rule. A fixture that"
    echo "      cannot compile proves nothing about the behavior it is meant to exercise."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

# ── 1. the resolver answers only for 3.x journal segments ──
assert_go_test_goes_red \
  "the resolver lists the folder of any path, a 2.x messages.jsonl included" \
  "$UNIFIED" \
  $'\tif unifiedSessionID(path) == "" {\n\t\treturn ""\n\t}\n\tjournal := filepath.Dir(path)' \
  $'\tjournal := filepath.Dir(path)' \
  'TestCurrentTranscript_IgnoresNonSegments$' \
  'messages.jsonl'

# ── 2. a fresh parser starts its high-water mark at zero (#2191's contract) ──
assert_go_test_goes_red \
  "a fresh parser seeds its mark from the segment's first envelope" \
  "$ENVELOPE" \
  $'\tprev := p.unified.cursor\n' \
  $'\tif p.unified.cursor == (tailer.UsageBreakdown{}) {\n\t\tp.unified.cursor = cum\n\t}\n\tprev := p.unified.cursor\n' \
  'TestUnifiedParser_FixtureSegmentsReportSessionTotals$' \
  "want the envelope's totalTokens"

# ── 3. the mark is saved with the tailer's ledger ──
assert_go_test_goes_red \
  "a restart resumes with the parser's mark back at zero" \
  "$LEDGER" \
  $'\treturn tailer.ParserLedger{CumCursor: &cursor}' \
  $'\t_ = cursor\n\treturn tailer.ParserLedger{}' \
  'TestUnifiedParser_RestartMidSegmentDoesNotDoubleCount$' \
  'not counted twice'

# ── 4. a segment's first record is read, never skipped ──
assert_go_test_goes_red \
  "command_reserved turn/start is skipped like the other bookkeeping records" \
  "$PARSER" \
  $'\tev.EventType = "turn_start"' \
  $'\tev.Skip = true' \
  'TestUnifiedParser_SegmentPrefixIsNeverAllSkipped$' \
  'want a turn start'

# ── 5. the user message carries the session's creation time ──
assert_go_test_goes_red \
  "the turn's user message keeps its own time, so elapsed time restarts per turn" \
  "$ENVELOPE" \
  $'\t\t\tev.Timestamp = created\n' \
  $'\t\t\t_ = created\n' \
  'TestUnifiedParser_ElapsedTimeRunsFromSessionCreation$' \
  'want session.createdAt'

# ── 6. the turn end closes what the parser still holds open (assumed shape) ──
assert_go_test_goes_red \
  "an idle envelope leaves an open prompt open" \
  "$ENVELOPE" \
  $'\t\tp.closeOpen(ev)\n' \
  $'\t\t_ = p.closeOpen\n' \
  'TestUnifiedParser_TurnEndClosesWhatIsStillOpen$' \
  'want the open cb-1 released'

# ── 7. only approval and user_input callbacks wait on the user ──
assert_go_test_goes_red \
  "every callback kind opens a prompt" \
  "$PROMPTS" \
  $'\tif id == "" || !waitingCallbackKinds[jsonString(payload, "kind")] {' \
  $'\tif id == "" {' \
  'TestUnifiedParser_CallbackKinds$' \
  'callback kind "client_tool"'

# ── 8. an answer Vibe discarded is not the last answer ──
assert_go_test_goes_red \
  "the interrupted turn's discarded essay becomes the last assistant text" \
  "$ENTRIES" \
  $'jsonString(jsonObject(entry, "outcome"), "type") == "discarded" || ' \
  '' \
  'TestUnifiedParser_InterruptEndsTheTurnWithoutError$' \
  'want the discarded essay left out'

# ── 9. Vibe 3's process, vibe-rs, is matched (measured: no PID was ever bound) ──
assert_go_test_goes_red \
  "the process pattern matches only Vibe 2.x's Python command lines" \
  "$ADAPTER" \
  '`(^|/)vibe( |$)|mistral-vibe/bin/python|(^|/)vibe-rs( |$)`' \
  '`(^|/)vibe( |$)|mistral-vibe/bin/python`' \
  'TestProcessCmdRegex_Vibe3Processes$' \
  'want true'

# ── 10. a subagent's unified/child-*/ store is not a session ──
assert_go_test_goes_red \
  "a subagent's child store is minted as a top-level session" \
  "$PATHRULE" \
  $'\tif strings.HasPrefix(filepath.Base(sessionDir), vibeChildStorePrefix) {' \
  $'\tif strings.HasPrefix(filepath.Base(sessionDir), vibeChildStorePrefix) && false {' \
  'TestUnifiedChildStoreIsNotASession$' \
  'no session for a subagent store'

# ── 11. vibe-rs's helper processes are never taken for sessions ──
assert_go_test_goes_red \
  "the adapter declares no argv exclusion for vibe-app-server and vibe-background" \
  "$AGENT" \
  $'\t\t\tExcludeArgv:   isHelperArgv,\n' \
  '' \
  'TestExcludeArgv_Vibe3HelperProcesses$' \
  'declares no ExcludeArgv'

# ── 12. PID discovery drops the helpers too, not only the scanner ──
assert_go_test_goes_red \
  "DiscoverPID passes no argv exclusion, so the app-server helper can win" \
  "$PID" \
  'return discoverByCWDAndCmdLine(processCmdPattern, cwd, disambiguate, isHelperArgv)' \
  'return discoverByCWDAndCmdLine(processCmdPattern, cwd, disambiguate, nil)' \
  'TestDiscoverPID_DropsHelperCandidates$' \
  'with the app-server helper (200) dropped'

# ── /compact: work until its receipt ────────────────────────────────────────
assert_go_test_goes_red \
  "a /compact command opens nothing" \
  "$PARSER" \
  'p.unified.compacting = jsonString(payload, "client_command_id")' \
  '_ = payload' \
  'TestUnifiedParser_CompactionIsWorkUntilItsReceipt$' \
  'while compacting: LastEventType'

assert_go_test_goes_red \
  "a failed or archived session counts as compacting" \
  "$ENVELOPE" \
  'typ == "idle" && p.unified.compacting != ""' \
  'p.unified.compacting != ""' \
  'TestUnifiedParser_CompactionAlwaysEnds$' \
  'want turn_done'

assert_go_test_goes_red \
  "the next prompt leaves the compaction open" \
  "$PARSER" \
  $'\t\tp.endCompaction()\n\t\tev.EventType = "turn_start"' \
  $'\t\tev.EventType = "turn_start"' \
  'TestUnifiedParser_CompactionAlwaysEnds$' \
  'want turn_done'

assert_go_test_goes_red \
  "an abandoned command's receipt is skipped" \
  "$PARSER" \
  'case recordReceiptSucceeded, recordReceiptFailed:' \
  'case recordReceiptSucceeded:' \
  'TestUnifiedParser_CompactionAlwaysEnds$' \
  'want turn_done'

assert_go_test_goes_red \
  "any command's receipt ends the compaction" \
  "$PARSER" \
  'if id == "" || id != p.unified.compacting' \
  'if id == ""' \
  'TestUnifiedParser_OtherReceiptsAreNotEvents$' \
  'want skipped'

assert_go_test_goes_red \
  "the failed turn's error is lost with the compaction" \
  "$PARSER" \
  'ev.SessionError = p.unified.compactionError' \
  '_ = p.unified.compactionError' \
  'TestUnifiedParser_CompactionKeepsTheFailedTurnsError$' \
  $'want turn_done with the turn\'s rate_limit error'

assert_go_test_goes_red \
  "the failed turn's error is shown while compacting" \
  "$ENVELOPE" \
  'p.unified.compactionError = sessionError' \
  'p.unified.compactionError, ev.SessionError = sessionError, sessionError' \
  'TestUnifiedParser_CompactionKeepsTheFailedTurnsError$' \
  'the session is at work'

# ── 13. the detector tests' fixture waits for the startup re-evaluation ──
# This one mutates a test fixture. Without the wait, the re-evaluation could
# read the first of two records a test appends, and
# TestSessionDetector_VibeUnified_NewSegmentPrefixReadsAsTurnStart failed in CI.
PKG="./core/application/services/"
assert_go_test_goes_red \
  "the Vibe detector fixture starts without waiting for the startup re-evaluation" \
  "core/application/services/session_detector_vibe_unified_test.go" \
  $'\trunDetector(f.t, det)\n\tf.barrier()\n' \
  $'\trunDetector(f.t, det)\n' \
  'TestVibeFixture_StartWaitsForTheStartupReevaluation$' \
  'start did not wait for the startup re-evaluation'

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
