#!/usr/bin/env bash
# kiroide-mutations_test.sh — committed mutation fixture for issue #513's
# Kiro IDE adapter (core/adapters/inbound/agents/kiroide) and the Kiro V3
# store package it reads through (core/adapters/inbound/agents/kirov3).
#
# WHY THIS FILE EXISTS. The adapter is new, so its tests have no "before the
# fix" to run red. Each mutation below breaks one thing the tests claim to
# protect and requires the named test to go red with its own message:
#
#   1. the path rule accepts any .jsonl     → kiro-cli's cli/<uuid>.jsonl,
#      nested inside this adapter's root, would mint kiro-ide sessions;
#   2. every attributed session is claimed  → the real kiro-cli V3 session in
#      the shared store would be shown as Kiro IDE;
#   3. the lease is not consulted           → a live IDE chat is invisible
#      until Kiro writes session_start, which it does after the first turn;
#   4. no SharedPIDOwner is declared        → every chat of a Kiro window but
#      one is deleted, since all are leased to one extension host;
#   5. the prompt scan stops at the first row → session_start, written LAST,
#      is never read;
#   6. the tailer ignores a reported context percentage → Kiro sessions show
#      no context fill;
#   7. waiting opens on the user row        → the tailer wipes it in the same
#      call and a waiting session reads as working after a backfill;
#   8. IdleFlush not applying the waiting status → a session.json status
#      change with no new row never reaches the session;
#   9. a status-only event typed permission_completed → releasing a finished
#      turn moves it off turn_done, and the classifier reads it as working;
#  10. an unreadable session.json counts as "not waiting" → a half-written
#      rewrite releases an open prompt;
#  11. the failed latch survives a user row → a multi-turn backfill of a failed
#      session ends without its error, because the tailer cleared it;
#  12. IdleFlush ignores the failed status  → a session that fails after its
#      last row never shows the error;
#  13. the lease PID is trusted without the liveness check, and
#  14. the argv check accepts any live process → a lease left by a crash binds
#      a session to whatever process now has that PID;
#  15. the process pattern widened to the Kiro bundle → the "Kiro Helper"
#      processes match too;
#  16. turn_end skipped                     → a finished turn stays working;
#  17. turn_start skipped                   → a turn that has only started reads
#      as the user's prompt rather than working;
#  18. the parser drops contextUsage        → no context fill;
#  19. the model is not read from session.json → no model;
#  20. pending_interaction skipped          → a session waiting on a tool
#      approval reads as working, the defect the live acceptance run found;
#  21. interaction_resolved closing nothing → an answered approval keeps the
#      session waiting until the next user row;
#  22. turn_end not closing the turn's open prompts → a turn that ends with
#      an approval unresolved stays waiting;
#  23. an interaction_resolved naming no open prompt not skipped → a
#      resolution written after turn_end moves the finished turn to working;
#  24. the client line not read             → a session of Kiro IDE 1.7.76 is
#      not listed by a daemon that starts after Kiro quit;
#  25. the product name taken for the line  → a kiro-cli session, whose prompt
#      names Kiro IDE too, is shown as Kiro IDE;
#  26. the window of another model taken, and
#  27. the tailer dropping a reported window → a wrong context window, or none;
#  28. the answer "the owner is gone" not acted on → a chat whose Kiro was
#      killed in mid-turn stays working, the defect of #2192;
#  29–43. the guards that keep a chat that may be alive on the list:
#      29 a failed lookup is no proof; 30 the last look decides, not the first;
#      31 a subagent goes with its parent; 32 a chat bound meanwhile stays;
#      33/34 another host's lease; 35 no host name at all; 36 another client's
#      lease; 37 a chat written after its lease's process went silent; 38 a chat
#      that cannot be read; 39 a command line that cannot be read; 40 a renamed
#      Kiro; 41 any system but macOS, for a reused process id; 42 a process of
#      another user; 43 an id that names no process;
#  44. the admission of an old transcript taking the proof for a failed lookup
#      → the log says that nobody could be asked.
#
# 9–15 were added for the review of #513; 9–12 were also seen red on the code
# before those fixes (the review's own defect tests). 20–21 were added with
# the fix for the live acceptance run's finding; the test they break,
# TestClassifyState_KiroIDE_ToolApprovalWait, was also seen red on the code
# before that fix. 22–23 were added for that fix's review; the test they
# break, TestClassifyState_KiroIDE_TurnEndClosesApproval, was seen red on the
# code before those changes. 24–27 were added with the fixes for #2192; the
# tests 24 and 27 break were seen red on the code before them. 28–44 were added
# with the fix for the killed chat; the test 28 breaks was seen red on the code
# before it.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on codex-shared-pid-owner-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: kiroide-mutations — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: kiroide-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "kiroide-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/kiroide-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running this mutation)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so it does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the behaviour. A fixture"
    echo "      that cannot compile proves nothing about what it is meant to exercise."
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

ADAPTER="core/adapters/inbound/agents/kiroide/adapter.go"
AGENT="core/adapters/inbound/agents/kiroide/agent.go"
ATTR="core/adapters/inbound/agents/kirov3/attribution.go"
PARSER="core/adapters/inbound/agents/kirov3/parser.go"
META="core/adapters/inbound/agents/kirov3/meta.go"
TAILER="core/pkg/tailer/tailer_metrics.go"
KIROIDE_PKG="./core/adapters/inbound/agents/kiroide/"
KIROV3_PKG="./core/adapters/inbound/agents/kirov3/"

# ── 1. path rule accepts any .jsonl ──
assert_go_test_goes_red \
  "v3SessionID accepting any .jsonl under the root" \
  "$ADAPTER" \
  $'\tif filepath.Base(path) != kirov3.TranscriptFilename {\n\t\treturn ""\n\t}\n\tsessionDir := filepath.Dir(path)\n\tid := filepath.Base(sessionDir)\n\tif !sessionDirPattern' \
  $'\tif filepath.Ext(path) != ".jsonl" {\n\t\treturn ""\n\t}\n\tsessionDir := filepath.Dir(path)\n\tid := filepath.Base(sessionDir)\n\treturn id\n\tif !sessionDirPattern' \
  "$KIROIDE_PKG" "^TestV3SessionID_PathPinning\$" \
  'v3SessionID("/Users/x/.kiro/sessions/cli/'

# ── 2. every attributed session is claimed ──
assert_go_test_goes_red \
  "sessionIDFromPath claiming sessions of every client" \
  "$ADAPTER" \
  $'\tcase kirov3.ClientIDE:\n\t\treturn id' \
  $'\tcase kirov3.ClientIDE, kirov3.ClientCLI, kirov3.ClientOther:\n\t\treturn id' \
  "$KIROIDE_PKG" "^TestSessionIDFromPath_ClaimsOnlyIDESessions\$" \
  "kiro-cli V3 session: sessionIDFromPath"

# ── 3. the lease is not consulted ──
assert_go_test_goes_red \
  "attribution ignoring the session lease" \
  "$ATTR" \
  'if l := ReadLease(leaseDir, filepath.Base(sessionDir)); l != nil && l.ClientName != "" {' \
  'if l := ReadLease(leaseDir, filepath.Base(sessionDir)); false && l != nil {' \
  "$KIROIDE_PKG" "^TestSessionIDFromPath_LeaseClaimsBeforeSessionStart\$" \
  "leased session without session_start"

# ── 4. no SharedPIDOwner: one run per same-PID path, so each must go red alone ──
for path in assignment periodic; do
  assert_go_test_goes_red \
    "kiro-ide declaring no SharedPIDOwner ($path path)" \
    "$AGENT" \
    $'\t\t\tSharedPIDOwner: OwnsSharedPID,\n' \
    '' \
    "./core/application/services/" "^TestKiroIDE_ConcurrentRootsKeepTheExtensionHostPID\$/^${path}\$" \
    "$path path removed a Kiro IDE root leased to the shared extension host"
done

# ── 5. the prompt scan stops at the first row ──
assert_go_test_goes_red \
  "prompt scan giving up before session_start" \
  "$ATTR" \
  $'\t\tif !bytes.Contains(line, sessionStartNeedle) {\n\t\t\tcontinue\n\t\t}' \
  $'\t\tif !bytes.Contains(line, sessionStartNeedle) {\n\t\t\treturn ClientUnknown\n\t\t}' \
  "$KIROV3_PKG" "^TestAttribution_PromptFallback_SessionStartLast\$" \
  "real kiro-cli session: Client ="

# ── 6. the tailer ignores a reported context percentage ──
assert_go_test_goes_red \
  "tailer ignoring ParsedEvent.ContextUtilizationPct" \
  "$TAILER" \
  $'\tif t.metrics.TotalTokens == 0 && t.reportedContextPct > 0 {' \
  $'\tif false && t.reportedContextPct > 0 {' \
  "./core/pkg/tailer/" "^TestReportedContextPct_IsTheUtilization\$" \
  "want the latest report 83 / warning"

# ── 7. waiting opens on the user row ──
assert_go_test_goes_red \
  "waiting request opened on a row the tailer clears" \
  "$PARSER" \
  $'\tif ev.ClearToolNames {\n\t\tp.waiting = false\n\t\treturn\n\t}\n' \
  '' \
  "$KIROV3_PKG" "^TestParser_WaitingFromSessionStatus\$" \
  "did not leave the session waiting after a backfill"

# ── 8. IdleFlush not applying the waiting status ──
assert_go_test_goes_red \
  "IdleFlush not applying the waiting status" \
  "$PARSER" \
  $'\tp.applyWaiting(m, ev)\n\tp.applyFailed(m, ev)\n\tif ev.SessionError != nil {' \
  $'\tp.applyFailed(m, ev)\n\tif ev.SessionError != nil {' \
  "$KIROV3_PKG" "^TestParser_WaitingFromSessionStatus\$" \
  "status idle with no new row did not release the waiting session"

PID="core/adapters/inbound/agents/kiroide/pid.go"

# ── 9. a status-only event typed permission_completed ──
assert_go_test_goes_red \
  "status event not typed after the turn" \
  "$PARSER" \
  $'\tt := p.turnType\n\tif t == "" {' \
  $'\tt := ""\n\tif t == "" {' \
  "$KIROV3_PKG" "^TestParser_WaitingFromSessionStatus\$" \
  'after releasing a finished turn LastEventType = "permission_completed"'

# ── 10. an unreadable session.json counts as "not waiting" ──
assert_go_test_goes_red \
  "unreadable session.json releasing a waiting prompt" \
  "$PARSER" \
  $'\tif m == nil {\n\t\treturn\n\t}\n\twaiting := m.Status == StatusWaitingOnUser' \
  $'\tif m == nil {\n\t\tm = &Meta{}\n\t}\n\twaiting := m.Status == StatusWaitingOnUser' \
  "$KIROV3_PKG" "^TestParser_UnreadableSessionJSON_KeepsWaiting\$" \
  "a half-written session.json released the waiting session"

# ── 11. the failed latch survives a user row ──
assert_go_test_goes_red \
  "failed latch not reset on a user row" \
  "$PARSER" \
  $'\tif ev.ClearToolNames {\n\t\tp.failed = false\n\t\treturn\n\t}' \
  $'\tif ev.ClearToolNames {\n\t\treturn\n\t}' \
  "$KIROV3_PKG" "^TestParser_FailedStatus_SurvivesMultiTurnBackfill\$" \
  "after a two-turn backfill SessionError = <nil>"

# ── 12. IdleFlush ignores the failed status ──
assert_go_test_goes_red \
  "IdleFlush not raising a failed status" \
  "$PARSER" \
  $'\tp.applyWaiting(m, ev)\n\tp.applyFailed(m, ev)\n\tif ev.SessionError != nil {' \
  $'\tp.applyWaiting(m, ev)\n\tif ev.SessionError != nil {' \
  "$KIROV3_PKG" "^TestParser_FailedStatus_WithoutNewRow\$" \
  "status failed with no new row: SessionError = <nil>"

# ── 13. the lease PID is trusted without the liveness check ──
assert_go_test_goes_red \
  "DiscoverPID trusting a lease PID unchecked" \
  "$PID" \
  $'\tif isLiveKiroProcess(lease.PID) {' \
  $'\tif true || isLiveKiroProcess(lease.PID) {' \
  "$KIROIDE_PKG" "^TestDiscoverPID_FromLease\$" \
  "lease naming a dead or non-Kiro pid"

# ── 14. the argv check accepts any live process ──
assert_go_test_goes_red \
  "isLiveKiroProcess accepting a non-Kiro argv" \
  "$PID" \
  'return len(argv) > 0 && strings.Contains(strings.Join(argv, " "), kiroBundleMarker)' \
  'return len(argv) > 0 && strings.Contains(strings.Join(argv, " "), "")' \
  "$KIROIDE_PKG" "^TestIsLiveKiroProcess\$" \
  "the test binary itself (alive, no Kiro argv): isLiveKiroProcess = true"

# ── 15. the process pattern widened to the Kiro bundle ──
assert_go_test_goes_red \
  "processCmdPattern matching the Kiro helpers" \
  "$AGENT" \
  'const processCmdPattern = `(^|/)Kiro\.app/Contents/MacOS/Kiro( |$)`' \
  'const processCmdPattern = `Kiro\.app/Contents/`' \
  "$KIROIDE_PKG" "^TestProcessCmdRegex\$" \
  "processCmdRegex accepted"

# ── 16–19. the row mapping and the session.json metrics ──
assert_go_test_goes_red \
  "turn_end not mapped to turn_done" \
  "$PARSER" \
  $'\tcase rowTurnEnd:\n\t\tev.EventType = "turn_done"' \
  $'\tcase rowTurnEnd:\n\t\tev.Skip = true' \
  "$KIROV3_PKG" "^TestParser_RealSession_WorkingThenReady\$" \
  "after turn_end LastEventType"

assert_go_test_goes_red \
  "turn_start skipped" \
  "$PARSER" \
  $'\tcase rowTurnStart:\n\t\tev.EventType = "turn_start"' \
  $'\tcase rowTurnStart:\n\t\tev.Skip = true' \
  "$KIROV3_PKG" "^TestParser_TurnStart_IsWorking\$" \
  'LastEventType = "user_message", want turn_start'

assert_go_test_goes_red \
  "contextUsage percentage dropped" \
  "$PARSER" \
  $'\t\tev.ContextUtilizationPct = pct' \
  $'\t\t_ = pct' \
  "$KIROV3_PKG" "^TestParser_Metrics_ModelAndContext\$" \
  "ContextUtilization = 0"

assert_go_test_goes_red \
  "model not read from session.json" \
  "$PARSER" \
  $'\t\tev.ModelName = tailer.NormalizeModelName(m.ModelID)' \
  $'\t\t_ = m.ModelID' \
  "$KIROV3_PKG" "^TestParser_Metrics_ModelAndContext\$" \
  'ModelName = "", want'

# ── 20–21. the tool-approval wait, on the real Kiro IDE approval sessions ──
SERVICES_PKG="./core/application/services/"

assert_go_test_goes_red \
  "pending_interaction skipped" \
  "$PARSER" \
  $'\tcase rowPendingInteraction:\n\t\tp.parsePendingInteraction(payload, ev)' \
  $'\tcase rowPendingInteraction:\n\t\tev.Skip = true' \
  "$SERVICES_PKG" "^TestClassifyState_KiroIDE_ToolApprovalWait\$" \
  'tool approval pending: state = "working"'

assert_go_test_goes_red \
  "interaction_resolved closing no prompt" \
  "$PARSER" \
  $'\tev.PermissionResolvedIDs = []string{id}' \
  $'\t_ = id' \
  "$SERVICES_PKG" "^TestClassifyState_KiroIDE_ToolApprovalWait\$" \
  'approval resolved (selected), turn not ended: state = "waiting"'

# ── 22–23. a turn_end closes its turn's prompts (synthesized orderings) ──
assert_go_test_goes_red \
  "turn_end not closing the turn's open prompts" \
  "$PARSER" \
  $'\t\tev.PermissionResolvedIDs = p.drainOpenInteractions()' \
  '' \
  "$SERVICES_PKG" "^TestClassifyState_KiroIDE_TurnEndClosesApproval\$" \
  'turn_end with no interaction_resolved: state = "waiting"'

assert_go_test_goes_red \
  "interaction_resolved naming no open prompt not skipped" \
  "$PARSER" \
  $'\tif _, open := p.openInteractions[id]; !open {' \
  $'\tif _, open := p.openInteractions[id]; false && !open {' \
  "$SERVICES_PKG" "^TestClassifyState_KiroIDE_TurnEndClosesApproval\$" \
  'interaction_resolved after the turn ended: state = "working"'

# ── 24–25. the client of a session without a lease ──
assert_go_test_goes_red \
  "the IDE's client line not read" \
  "$ATTR" \
  $'\tcase strings.Contains(content, clientLineIDE):' \
  $'\tcase false && strings.Contains(content, clientLineIDE):' \
  "$KIROV3_PKG" "^TestClientFromPrompt\$" \
  'Client: Kiro IDE\nSession ID: sess_x\n") = 3, want 1'

assert_go_test_goes_red \
  "the product name taken for the client line" \
  "$ATTR" \
  $'\tcase strings.Contains(content, clientLineIDE):' \
  $'\tcase strings.Contains(content, "Kiro IDE"):' \
  "$KIROV3_PKG" "^TestClientFromPrompt\$" \
  'Client: Kiro CLI\nSession ID: sess_x\n") = 1, want 2'

# ── 26–27. the context window ──
assert_go_test_goes_red \
  "the window of another model taken" \
  "$META" \
  $'\tif m.Window.ModelID != m.ModelID {' \
  $'\tif false && m.Window.ModelID != m.ModelID {' \
  "$KIROV3_PKG" "^TestParser_ContextWindow\$" \
  'ContextWindow = 200000, want 0'

assert_go_test_goes_red \
  "the tailer dropping a reported window" \
  "$TAILER" \
  $'\t\tt.metrics.ContextWindow = t.contextWindowOverride\n' \
  '' \
  "./core/pkg/tailer/" "^TestReportedContextPct_KeepsTheReportedWindow\$" \
  'ContextWindow=0 ContextUtilization=12.5'

# ── 28–32. what the daemon does with the answer "the owner is gone" ──
PIDMGR_DISCOVER="core/application/services/pid_manager_discover.go"
PIDMGR_EXIT="core/application/services/pid_manager_exit.go"

assert_go_test_goes_red \
  "the owner-gone answer not acted on" \
  "$PIDMGR_DISCOVER" \
  $'\tif errors.Is(err, agent.ErrOwnerGone) {\n\t\tpm.endOwnerlessRoot(sessionID)' \
  $'\tif false && errors.Is(err, agent.ErrOwnerGone) {\n\t\tpm.endOwnerlessRoot(sessionID)' \
  "$SERVICES_PKG" "^TestSessionDetector_KiroIDE_ChatKilledInMidTurnIsRemoved\$" \
  'sess_dead: Kiro is gone, and after'

assert_go_test_goes_red \
  "a failed lookup ending a session" \
  "$PIDMGR_DISCOVER" \
  $'\tif errors.Is(err, agent.ErrOwnerGone) {\n\t\tpm.endOwnerlessRoot(sessionID)' \
  $'\tif err != nil {\n\t\tpm.endOwnerlessRoot(sessionID)' \
  "$SERVICES_PKG" "^TestDiscoverPIDWithRetry_OnlyOwnerGoneEndsASession\$" \
  'lookup answering "failed": session present = false'

assert_go_test_goes_red \
  "an early look ending a session" \
  "$PIDMGR_DISCOVER" \
  $'found, err = pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter); found {' \
  $'found, err = pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter); errors.Is(err, agent.ErrOwnerGone) {\n\t\t\tbreak\n\t\t} else if found {' \
  "$SERVICES_PKG" "^TestDiscoverPIDWithRetry_KiroIDE_KeepsALiveChat\$" \
  'sess_reopened was removed'

assert_go_test_goes_red \
  "a subagent removed on its own" \
  "$PIDMGR_DISCOVER" \
  $'state.PID == 0 && state.ParentSessionID == ""\n\tpm.assignMu.Unlock()\n\tif !ownerless' \
  $'state.PID == 0\n\tpm.assignMu.Unlock()\n\tif !ownerless' \
  "$SERVICES_PKG" "^TestDiscoverPIDWithRetry_KiroIDE_KeepsALiveChat\$" \
  'sess_child was removed'

assert_go_test_goes_red \
  "a session bound meanwhile removed" \
  "$PIDMGR_DISCOVER" \
  $'state != nil && state.PID == 0 && state.ParentSessionID == ""\n\tpm.assignMu.Unlock()\n\tif !ownerless' \
  $'state != nil && state.ParentSessionID == ""\n\tpm.assignMu.Unlock()\n\tif !ownerless' \
  "$SERVICES_PKG" "^TestDiscoverPIDWithRetry_OnlyOwnerGoneEndsASession\$" \
  'lookup answering "bound": session present = false'

# ── 33–43. what a lease proves about its process ──
LEASE="core/adapters/inbound/agents/kirov3/lease.go"
LIVENESS="core/adapters/inbound/agents/processlifecycle/liveness_unix.go"

# The case name goes into a shell command in single quotes, so it has none.
assert_owner_gone_goes_red() { # <label> <file> <anchor> <replacement> <case>
  assert_go_test_goes_red "$1" "$2" "$3" "$4" \
    "$KIROIDE_PKG" "^TestDiscoverPID_OwnerGone\$/^${5// /_}\$" \
    'owner gone = true, want false'
}

assert_owner_gone_goes_red "another host's lease believed" "$PID" \
  $'\tif !lease.ThisHost {' $'\tif false && !lease.ThisHost {' \
  "a lease of another host"

assert_owner_gone_goes_red "the lease's host not compared" "$LEASE" \
  'sameHost(file.HostID, host)' 'file.HostID != "" && host != ""' \
  "a lease of another host"

assert_go_test_goes_red \
  "two unknown host names taken for one host" \
  "$LEASE" \
  'return host != "" && hostID == host' \
  'return hostID == host' \
  "$KIROV3_PKG" "^TestSameHost\$" \
  'sameHost("", "") = true'

assert_owner_gone_goes_red "another client's lease believed" "$PID" \
  'if lease == nil || lease.ClientName != kirov3.ClientNameIDE {' \
  'if lease == nil || lease.ClientName == "" {' \
  "a lease of another client"

assert_owner_gone_goes_red "a wider margin after the last beat" "$PID" \
  'lease.Beat.Add(2*kirov3.BeatInterval)' \
  'lease.Beat.Add(3*kirov3.BeatInterval)' \
  "written just after two beats"

assert_owner_gone_goes_red "a chat that cannot be read removed on its lease alone" "$PID" \
  $'\tif err != nil || fi.ModTime().After(' \
  $'\tif err == nil && fi.ModTime().After(' \
  "a transcript that cannot be read"

assert_owner_gone_goes_red "an unreadable command line taken for another program" "$PID" \
  'return len(argv) > 0 && !strings.Contains(strings.ToLower(' \
  'return !strings.Contains(strings.ToLower(' \
  "a command line that cannot be read"

assert_owner_gone_goes_red "a renamed Kiro taken for another program" "$PID" \
  '!strings.Contains(strings.ToLower(strings.Join(argv, " ")), "kiro")' \
  '!strings.Contains(strings.Join(argv, " "), kiroBundleMarker)' \
  "a renamed Kiro"

assert_owner_gone_goes_red "a reused process id judged outside macOS" "$PID" \
  $'\tif !kiroProcessesKnown {' $'\tif false && !kiroProcessesKnown {' \
  "another program, not on macOS"

assert_go_test_goes_red \
  "a process that may not be signalled counted as gone" \
  "$LIVENESS" \
  'syscall.Kill(pid, 0) == syscall.ESRCH' \
  'syscall.Kill(pid, 0) != nil' \
  "./core/adapters/inbound/agents/processlifecycle/" "^TestIsGone\$" \
  "another user's process: IsGone(1) = true"

assert_go_test_goes_red \
  "a pid that names no process counted as gone" \
  "$LIVENESS" \
  'return pid > 0 && syscall.Kill(pid, 0) == syscall.ESRCH' \
  'return syscall.Kill(pid, 0) == syscall.ESRCH' \
  "./core/adapters/inbound/agents/processlifecycle/" "^TestIsGone\$" \
  'a process group: IsGone('

# ── 44. the admission of an old transcript ──
assert_go_test_goes_red \
  "the proof taken for a failed lookup" \
  "$PIDMGR_EXIT" \
  $'\tif errors.Is(err, agent.ErrOwnerGone) {\n\t\treturn 0, nil' \
  $'\tif false && errors.Is(err, agent.ErrOwnerGone) {\n\t\treturn 0, nil' \
  "$SERVICES_PKG" "^TestAdmitStaleTranscript_KiroIDEKilledChatIsNotRescuedByItsFolder\$" \
  'could not ask'

if [[ $fails -gt 0 ]]; then
  echo "kiroide-mutations: $fails FAILED"
  exit 1
fi
echo "kiroide-mutations: ALL PASS"
