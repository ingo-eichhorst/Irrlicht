#!/usr/bin/env bash
# access-record-mutations_test.sh — the committed mutation fixtures for the record
# of what agents accessed (issue #2375). A rule a change ADDS has no "before the
# fix" to run red (docs/testing-philosophy.md), so each one is broken on purpose
# here and its target test must go red with its own message.
#
# What a command names
#   C1 more of a URL than its host is kept
#   C2 a search text is taken for a file
#   C3 an option that is not known is passed over
#   C4 a name with a hidden part is kept as if it were whole
#   C5 a hidden part does not mark the call
#   C6 a program that is not known does not mark the call
#   C7 a directory change counts although nothing shows that it worked
#   C8 a directory change inside a condition counts
#   C9 a word with a sign of a script is taken for a file
#   C10 a here-document ends at a line that belongs to the one before it
# The record
#   R1 a second read from the start adds to the first
#   R2 deleted calls come back with the next read
#   R3 dropping the names forgets the open calls
#   R4 a second transcript empties the record
#   R5 a record claims a transcript that it has not read again
# From the transcript to the record
#   T1 a pass that goes on is taken for one from the start
#   T2 a refused call is taken for one that ran
#   T3 the folder of one Codex command becomes the folder of the session
#   T4 the Codex folder is lost in a restart
#   T5 an adapter reads tool calls and does not say so
#   T6 the calls of a pass are lost on the way to the session
#   T7 the detector does not hand its passes on
#   T8 an ended session is not read once more
#   T9 a second transcript is not told from the first
# What the user allowed
#   G1 calls are recorded without the permission
#   G2 names are kept without theirs
#   G3 names of a numbers-only session are kept
#   G4 a pass carries the names of a numbers-only session
#   G5 a permission taken back while no daemon ran is not noticed
#   G6 deleting a session leaves its subagents
#   G7 grant-all mode grants the record
#   G8 names stay when their folder is listed later
#   G9 the start does not ask the folder list
#   G10 writing a record again makes it younger
#   G11 old records stay while nobody asks
# The door
#   D1 another machine can read it
#   D2 the page of another site can read it
#   D3 irrlicht-ls does not tell a missing permission from a failure
#   D4 the newest targets are left out first
#   D5 the daemon does not connect the record; end to end
#   D6 taking the permission back deletes nothing; end to end
#
# Shape follows tools/lib/quota-log-mutations_test.sh: tools/mutate.sh applies each
# mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: access-record-mutations — $1 not found" >&2
    exit 1
  fi
  return 0
}

quote_output() {
  sed 's/^/      | /'
  return 0
}
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: access-record-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "access-record-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/access-record-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run-regex> <want-in-output>
#
# The test must FAIL under the mutation, must not fail by breaking the build,
# and must print want — a red for the wrong reason is not evidence.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE anchor means the surrounding text"
    echo "      moved and this fixture needs its anchor updated; it does NOT mean the guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard."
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

ACCESS_GO="core/domain/access/access.go"
TOUCHES_GO="core/domain/access/touches.go"
PROGRAMS_GO="core/domain/access/programs.go"
COMMAND_GO="core/domain/access/command.go"
SHELLWORDS_GO="core/domain/access/shellwords.go"
RECORD_GO="core/domain/access/record.go"
TAILER_GO="core/pkg/tailer/tailer.go"
CLAUDE_GO="core/adapters/inbound/agents/claudecode/access.go"
CODEX_GO="core/adapters/inbound/agents/codex/access.go"
CODEX_LEDGER_GO="core/adapters/inbound/agents/codex/parser_usage.go"
PI_GO="core/adapters/inbound/agents/pi/agent.go"
CONVERTER_GO="core/application/replayengine/metrics.go"
ENRICHER_GO="core/application/services/metadata_enricher.go"
FINISHED_GO="core/application/services/session_detector_finished_subagents.go"
SESSIONS_GO="core/application/services/session_detector_finished_sessions.go"
STORE_GO="core/adapters/outbound/filesystem/access_store.go"
RECORDER_GO="core/application/services/access_recorder.go"
NUMBERS_ONLY_GO="core/domain/session/numbers_only.go"
DAEMON_ACCESS_GO="core/cmd/irrlichd/access.go"
DETECTOR_GO="core/cmd/irrlichd/startup_detector.go"
MAIN_GO="core/cmd/irrlichd/main.go"
PERMISSION_GO="core/adapters/inbound/access/permission.go"
HANDLER_GO="core/adapters/inbound/access/handler.go"
LS_GO="core/cmd/irrlicht-ls/herdraccess.go"
ACCESS_PKG="./core/domain/access/"
SESSION_PKG="./core/domain/session/"
TAILER_PKG="./core/pkg/tailer/"
CLAUDE_PKG="./core/adapters/inbound/agents/claudecode/"
CODEX_PKG="./core/adapters/inbound/agents/codex/"
WIRING_PKG="./core/adapters/inbound/agents/agentwiring/"
SERVICES_PKG="./core/application/services/"
DOOR_PKG="./core/adapters/inbound/access/"
DAEMON_PKG="./core/cmd/irrlichd/"
LS_PKG="./core/cmd/irrlicht-ls/"

# ── What a command names ──

assert_go_test_goes_red \
  'C1 more of a URL than its host is kept' \
  "$ACCESS_GO" \
  $'\treturn cleanHost(u.Hostname())\n' \
  $'\t_ = u\n\treturn raw\n' \
  "$ACCESS_PKG" \
  'TestAddCommand_Reads' \
  'want "network reached api.example.com"'

assert_go_test_goes_red \
  'C2 a search text is taken for a file' \
  "$TOUCHES_GO" \
  $'\t\tfiles = files[1:]\n\t}\n\tr.files(a.values("-f", "--file"), Read)' \
  $'\t}\n\tr.files(a.values("-f", "--file"), Read)' \
  "$ACCESS_PKG" \
  'TestAddCommand_ContentIsNeverAName' \
  'gives the target'

assert_go_test_goes_red \
  'C3 an option that is not known is passed over' \
  "$PROGRAMS_GO" \
  $'\t\tcase strings.HasPrefix(text, "--"):\n\t\t\treturn a, false\n' \
  $'\t\tcase strings.HasPrefix(text, "--"):\n' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want it marked unknown'

assert_go_test_goes_red \
  'C4 a name with a hidden part is kept as if it were whole' \
  "$COMMAND_GO" \
  $'\t\t\targs[i] = w.certain()\n' \
  $'\t\t\t_ = i\n' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want ""'

assert_go_test_goes_red \
  'C5 a hidden part does not mark the call' \
  "$COMMAND_GO" \
  $'\t\tif w.hidden {\n\t\t\tr.fail()\n' \
  $'\t\tif w.hidden {\n' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want it marked unknown'

assert_go_test_goes_red \
  'C6 a program that is not known does not mark the call' \
  "$COMMAND_GO" \
  $'\tif !known {\n\t\tr.fail()\n' \
  $'\tif !known {\n' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want it marked unknown'

assert_go_test_goes_red \
  'C7 a directory change counts although nothing shows that it worked' \
  "$COMMAND_GO" \
  'if r.moved && cmd.end != "&&" && cmd.end != "|" {' \
  'if false {' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want it marked unknown'

assert_go_test_goes_red \
  'C8 a directory change inside a condition counts' \
  "$COMMAND_GO" \
  'ownShell && !r.compound && ' \
  'ownShell && ' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  '/work/app/x/c'

assert_go_test_goes_red \
  'C9 a word with a sign of a script is taken for a file' \
  "$COMMAND_GO" \
  'strings.ContainsAny(text, notInNames) || ' \
  '' \
  "$ACCESS_PKG" \
  'TestAddCommand_ContentIsNeverAName' \
  'gives the target'

assert_go_test_goes_red \
  'C10 a here-document ends at a line that belongs to the one before it' \
  "$SHELLWORDS_GO" \
  'if !h.quoted && strings.HasSuffix(line, `\`) {' \
  'if false {' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'file written /work/app/MARKER-content'

# ── The record ──

assert_go_test_goes_red \
  'R1 a second read from the start adds to the first' \
  "$RECORD_GO" \
  'changed = r.restart(p) || changed' \
  '_ = r.restart' \
  "$ACCESS_PKG" \
  'TestRecord_ReadFromStartAgainIsTheSame' \
  'record_test.go'

assert_go_test_goes_red \
  'R2 deleted calls come back with the next read' \
  "$RECORD_GO" \
  'if !done.IsZero() && !c.At.After(done) {' \
  'if false {' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_DeletedStaysDeleted' \
  'want the later call only'

assert_go_test_goes_red \
  'R3 dropping the names forgets the open calls' \
  "$RECORD_GO" \
  $'\t\tr.Open[i] = c.withoutNames()\n' \
  $'\t\t_ = i\n' \
  "$ACCESS_PKG" \
  'TestRecord_DropNames' \
  'a name is left'

assert_go_test_goes_red \
  'R4 a second transcript empties the record' \
  "$RECORD_GO" \
  'if changed && r.File != "" {' \
  'if false {' \
  "$ACCESS_PKG" \
  'TestRecord_GoesOnInAnotherFile' \
  'want the 4 calls of the first file'

assert_go_test_goes_red \
  'R5 a record claims a transcript that it has not read again' \
  "$RECORD_GO" \
  'r.Complete = !r.Continued' \
  'r.Complete = true' \
  "$ACCESS_PKG" \
  'TestRecord_GoesOnInAnotherFile' \
  'want what the second file has'

# ── From the transcript to the record ──

assert_go_test_goes_red \
  'T1 a pass that goes on is taken for one from the start' \
  "$TAILER_GO" \
  't.startAccessPass(startPos == 0)' \
  't.startAccessPass(true)' \
  "$TAILER_PKG" \
  'TestTailAndProcess_PassAccess' \
  'second pass ='

assert_go_test_goes_red \
  'C11 a here-document hides that a variable is shown' \
  "$COMMAND_GO" \
  $'\t\t\tif re.target.named {\n\t\t\t\tr.fail()' \
  $'\t\t\tif false {\n\t\t\t\tr.fail()' \
  "$ACCESS_PKG" \
  'TestAddCommand_SaysWhatItCannotRead' \
  'want it marked unknown'

assert_go_test_goes_red \
  'T2 a refused call is taken for one that ran' \
  "$CLAUDE_GO" \
  'Known: ran || refused, Refused: refused}' \
  'Known: ran || refused}' \
  "$CLAUDE_PKG" \
  'TestReadAccess_Decisions' \
  'Refused:true'

assert_go_test_goes_red \
  'T2b an error nobody knows is taken for a call that ran' \
  "$CLAUDE_GO" \
  'Known: ran || refused, Refused: refused}' \
  'Known: true, Refused: refused}' \
  "$CLAUDE_PKG" \
  'TestReadAccess_Decisions' \
  'a wording of a later version'

assert_go_test_goes_red \
  'T3 the folder of one Codex command becomes the folder of the session' \
  "$CODEX_GO" \
  'case "session_meta", "turn_context", "message":' \
  'default:' \
  "$CODEX_PKG" \
  'TestReadAccess_DirectoryOfOneCommand' \
  'after a command in /w/sub'

assert_go_test_goes_red \
  'T4 the Codex folder is lost in a restart' \
  "$CODEX_LEDGER_GO" \
  ', CWD: p.cwd}' \
  '}' \
  "$CODEX_PKG" \
  'TestReadAccess_DirectorySurvivesARestart' \
  'after a restart'

assert_go_test_goes_red \
  'T5 an adapter reads tool calls and does not say so' \
  "$PI_GO" \
  'a.ReadsAccess = true' \
  'a.ReadsAccess = false' \
  "$WIRING_PKG" \
  'TestReadAccess_OnRecordedSessions' \
  'ReadsAccess false'

assert_go_test_goes_red \
  'T6 the calls of a pass are lost on the way to the session' \
  "$CONVERTER_GO" \
  'm.PassAccess,' \
  'nil,' \
  "$WIRING_PKG" \
  'TestReadAccess_OnRecordedSessions' \
  '0 calls in its recordings'

assert_go_test_goes_red \
  'T7 the detector does not hand its passes on' \
  "$ENRICHER_GO" \
  $'\te.dropCoveredText(state, transcriptPath, alsoIn)\n\te.access.Observe(state)\n' \
  $'\te.dropCoveredText(state, transcriptPath, alsoIn)\n' \
  "$SERVICES_PKG" \
  'TestSessionDetector_RecordsEachPass' \
  'the stored session has the accesses'

assert_go_test_goes_red \
  'T8 an ended session is not read once more' \
  "$FINISHED_GO" \
  'if d.enricher.access.Records(state.Adapter) {' \
  'if false {' \
  "$SERVICES_PKG" \
  'TestSessionDetector_RecordsTheLastAccesses' \
  'want the last call'

assert_go_test_goes_red \
  'T9 a second transcript is not told from the first' \
  "$RECORDER_GO" \
  'pass.File = filepath.Base(state.TranscriptPath)' \
  'pass.File = ""' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_SecondTranscript' \
  'after a second transcript began'

# ── What the user allowed ──

assert_go_test_goes_red \
  'G1 calls are recorded without the permission' \
  "$RECORDER_GO" \
  $'\tif !r.mayCount() {\n\t\treturn\n\t}\n' \
  '' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_KeepsOnlyWhatIsAllowed' \
  'stored without the permission'

assert_go_test_goes_red \
  'G2 names are kept without theirs' \
  "$RECORDER_GO" \
  'if rec.NumbersOnly || !r.mayName() {' \
  'if rec.NumbersOnly {' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_KeepsOnlyWhatIsAllowed' \
  'a name was stored without its permission'

assert_go_test_goes_red \
  'G3 names of a numbers-only session are kept' \
  "$RECORDER_GO" \
  'if rec.NumbersOnly || !r.mayName() {' \
  'if !r.mayName() {' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_NumbersOnlyFolder' \
  'names are stored'

assert_go_test_goes_red \
  'G4 a pass carries the names of a numbers-only session' \
  "$NUMBERS_ONLY_GO" \
  $'\tm.PassAccess = m.PassAccess.WithoutNames()\n' \
  '' \
  "$SESSION_PKG" \
  'TestDropText_LeavesNoUnlistedText' \
  'Metrics.PassAccess.Calls.Targets.Name'

assert_go_test_goes_red \
  'G5 a permission taken back while no daemon ran is not noticed' \
  "$DAEMON_ACCESS_GO" \
  $'\terr := recorder.Settle(func(' \
  $'\tvar err error\n\t_ = (func(' \
  "$DAEMON_PKG" \
  'TestConnectAccess_SettlesWhatIsStored' \
  'is still stored'

assert_go_test_goes_red \
  'G6 deleting a session leaves its subagents' \
  "$RECORDER_GO" \
  'if rec.ParentID != "" && ids[rec.ParentID] || pick(rec) {' \
  'if pick(rec) {' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_Delete' \
  'want it deleted: true'

assert_go_test_goes_red \
  'G7 grant-all mode grants the record' \
  "$PERMISSION_GO" \
  $'\t\t\tKey:                   PermissionKeyCounts,\n\t\t\tKind:                  permission.KindObserve,\n\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tKey:                   PermissionKeyCounts,\n\t\t\tKind:                  permission.KindObserve,\n' \
  "$DAEMON_PKG" \
  'TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll' \
  'permissions requiring an explicit grant'

assert_go_test_goes_red \
  'G8 names stay when their folder is listed later' \
  "$RECORDER_GO" \
  'if covered[rec.SessionID] && !rec.NumbersOnly {' \
  'if false && covered[rec.SessionID] {' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_FolderListedLater' \
  'stored after the start'

assert_go_test_goes_red \
  'G9 the start does not ask the folder list' \
  "$DAEMON_ACCESS_GO" \
  ' || numbersOnly.CoversDir(folder)' \
  '' \
  "$DAEMON_PKG" \
  'TestConnectAccess_AsksTheFolderList' \
  'stored after the start'

assert_go_test_goes_red \
  'G10 writing a record again makes it younger' \
  "$STORE_GO" \
  'return os.Chtimes(path, time.Time{}, rec.LastUse())' \
  'return nil' \
  "$SERVICES_PKG" \
  'TestAccessRecorder_ExpiresAndForgets' \
  'after the retention of the old one'

assert_go_test_goes_red \
  'G11 old records stay while nobody asks' \
  "$SESSIONS_GO" \
  $'\td.enricher.access.Expire()\n' \
  '' \
  "$SERVICES_PKG" \
  'TestSessionDetector_ExpiresAccessRecords' \
  'still stored'

# ── The door ──

assert_go_test_goes_red \
  'D1 another machine can read it' \
  "$DAEMON_ACCESS_GO" \
  'localhostOnly(accessdoor.NewGetHandler(answers))' \
  'accessdoor.NewGetHandler(answers)' \
  "$DAEMON_PKG" \
  'TestAccessRoutesAnswerLoopbackOnly' \
  'GET from another machine'

assert_go_test_goes_red \
  'D2 the page of another site can read it' \
  "$HANDLER_GO" \
  $'func NewGetHandler(rec Recorder) http.HandlerFunc {\n\treturn func(w http.ResponseWriter, r *http.Request) {\n\t\tif httputil.IsCrossOriginBrowserRequest(r) {' \
  $'func NewGetHandler(rec Recorder) http.HandlerFunc {\n\treturn func(w http.ResponseWriter, r *http.Request) {\n\t\tif false {' \
  "$DOOR_PKG" \
  'TestHandlers' \
  'another site: 200'

assert_go_test_goes_red \
  'D3 irrlicht-ls does not tell a missing permission from a failure' \
  "$LS_GO" \
  'accessFailure{exitNotAllowed, errors.New(string(reason))}' \
  'errors.New(string(reason))' \
  "$LS_PKG" \
  'TestHerdrAccess_FailuresAreOneStderrLine' \
  'no permission: exit 1'

assert_go_test_goes_red \
  'D4 the newest targets are left out first' \
  "$LS_GO" \
  $'\t\tcase a.lastAt < b.lastAt:\n\t\t\treturn -1\n\t\tcase a.lastAt > b.lastAt:\n\t\t\treturn 1\n' \
  $'\t\tcase a.lastAt < b.lastAt:\n\t\t\treturn 1\n\t\tcase a.lastAt > b.lastAt:\n\t\t\treturn -1\n' \
  "$LS_PKG" \
  'TestHerdrAccess_StaysWithinTheLimit' \
  'want only newer ones'

assert_go_test_goes_red \
  'D5 the daemon does not connect the record; end to end' \
  "$DETECTOR_GO" \
  $'\tdetector.SetAccessRecorder(deps.Access)\n' \
  '' \
  "$DAEMON_PKG" \
  'TestAccessRecord$' \
  'does not have 1 calls'

assert_go_test_goes_red \
  'D6 taking the permission back deletes nothing; end to end' \
  "$MAIN_GO" \
  'effects.DeleteAccessRecord, effects.DropAccessNames = accessRecorder.DeleteAll, accessRecorder.DropNames' \
  'effects.DeleteAccessRecord, effects.DropAccessNames = func() error { return nil }, func() error { return nil }' \
  "$DAEMON_PKG" \
  'TestAccessRecord$' \
  'after the names were taken back'

if [[ $fails -gt 0 ]]; then
  echo "access-record-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "access-record-mutations: ok"
