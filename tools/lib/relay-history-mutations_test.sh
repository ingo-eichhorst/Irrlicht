#!/usr/bin/env bash
# relay-history-mutations_test.sh — the committed mutation fixtures for the history
# that a daemon sends to a relay (issue #2385). A guard a change ADDS has no "before
# the fix" to run red (docs/testing-philosophy.md), so each one is broken on purpose
# here and its target test must go red with its own message.
#
# Phase 1 — the switch (relay/history_switch.go, controller.go, irrlichd)
#   S1  an unreadable IRRLICHT_RELAY_HISTORY read as on
#   S2  an unreadable kept choice read as on
#   S3  a request turns sharing on although the environment turned it off
#   S4  the choice not kept over a restart
#   S5  a request without the field turns sharing on again
#   S6  an unreadable value in a request read as on
#   S7  a changed switch that leaves the old connection open
# Phase 2 — what the daemon sends (relay/forwarder.go, usage_log.go, filesystem)
#   D1  history sent to a relay that did not say it takes it
#   D2  the whole log sent before a waiting live event
#   D3  the relay not told that the log could not be read on
#   D4  a line that is still being written counted as read
#   D5  a replaced file read on from the old position
#   D6  a new column of the cost log that nobody decided about
# Phase 3 — what the relay keeps (irrlichtrelay/usage_store.go)
#   R1  a half-sent log shown as complete
#   R2  a log that is opened again added to the old rows
#   R3  two connections of one machine sharing their rows
#   R4  the rows kept after the connection ended
#   R5  the rows of a withdrawn token still counted
#   R6  no limit for one machine
#   R7  no limit for the relay
#   R8  long names not counted
#   R9  a damaged part skipped
#   R10 a machine that left not named any more
#   R11 what daemons sent written to the data folder
#   R12 what daemons sent written to the log
# Phase 4 — who gets which answer (irrlichtrelay, inbound/history)
#   A1  every caller answered from one workspace
#   A2  the route open without a token
#   A3  the answer readable for any website
#   A4  an unknown parameter ignored
#   A5  a chart answered whose values cannot be added up
#
# Shape follows tools/lib/kimi-plan-quota-mutations_test.sh: tools/mutate.sh applies
# each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: relay-history-mutations — $1 not found" >&2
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
  echo "FAIL: relay-history-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "relay-history-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/relay-history-mutations_test.sh" >&2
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

SWITCH_GO="core/adapters/outbound/relay/history_switch.go"
CONTROLLER_GO="core/adapters/outbound/relay/controller.go"
FORWARDER_GO="core/adapters/outbound/relay/forwarder.go"
SENDER_GO="core/adapters/outbound/relay/usage_log.go"
PUBLISH_GO="core/cmd/irrlichd/handlers_daemon.go"
READER_GO="core/adapters/outbound/filesystem/usage_log.go"
TRACKER_GO="core/adapters/outbound/filesystem/cost_tracker.go"
STORE_GO="core/cmd/irrlichtrelay/usage_store.go"
HUB_GO="core/cmd/irrlichtrelay/hub_daemon.go"
SERVE_GO="core/cmd/irrlichtrelay/serve.go"
HANDLER_GO="core/cmd/irrlichtrelay/history_handler.go"
BY_MACHINE_GO="core/adapters/inbound/history/by_machine.go"
RELAY_PKG="./core/adapters/outbound/relay/"
FILES_PKG="./core/adapters/outbound/filesystem/"
DAEMON_PKG="./core/cmd/irrlichd/"
HUB_PKG="./core/cmd/irrlichtrelay/"

# ── Phase 1 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "S1 reading an unreadable variable as on reddens the start-value table" \
  "$SWITCH_GO" \
  $'\t\ts.on = err == nil && on\n\t\ts.locked' \
  $'\t\ts.on = err != nil || on // mutated: unreadable means on (#2385 fixture)\n\t\ts.locked' \
  "$RELAY_PKG" \
  "TestHistorySwitchStartValue" \
  'on = true, want false'

assert_go_test_goes_red \
  "S2 reading an unreadable file as on reddens the start-value table" \
  "$SWITCH_GO" \
  $'\ts.on = err == nil && on\n\treturn s\n}' \
  $'\ts.on = err != nil || on // mutated: unreadable means on (#2385 fixture)\n\treturn s\n}' \
  "$RELAY_PKG" \
  "TestHistorySwitchStartValue" \
  'on = true, want false'

assert_go_test_goes_red \
  "S3 following a request against the variable reddens its test" \
  "$SWITCH_GO" \
  $'\tif on && s.locked {' \
  $'\tif false { // mutated: the variable does not hold (#2385 fixture)' \
  "$RELAY_PKG" \
  "TestHistorySwitchEnvironmentKeepsItOff" \
  'want it to stay off and the log to say why'

assert_go_test_goes_red \
  "S4 keeping the choice elsewhere reddens the restart test" \
  "$SWITCH_GO" \
  $'atomicfile.WriteFile(s.path, data)' \
  $'atomicfile.WriteFile(s.path+".lost", data) /* mutated (#2385 fixture) */' \
  "$RELAY_PKG" \
  "TestHistorySwitchKeepsItsState" \
  'after a restart the switch is true, want false'

assert_go_test_goes_red \
  "S5 reading a missing field as on reddens the older-app test" \
  "$PUBLISH_GO" \
  $'\t\tif req.History != nil {\n' \
  $'\t\tif req.History == nil {\n\t\t\treq.History = json.RawMessage("true") // mutated: missing means on (#2385 fixture)\n\t\t}\n\t\t{\n' \
  "$DAEMON_PKG" \
  "TestPutPublishHistorySwitch" \
  'an app without the switch turned sharing on again'

assert_go_test_goes_red \
  "S6 reading an unreadable request as on reddens the controller test" \
  "$CONTROLLER_GO" \
  $'\ton := value == "true"\n' \
  $'\ton := value != "false" // mutated: unreadable means on (#2385 fixture)\n' \
  "$RELAY_PKG" \
  "TestPublishControllerHistoryChoice" \
  'want off and one line'

assert_go_test_goes_red \
  "S7 keeping the old connection reddens the controller test" \
  "$CONTROLLER_GO" \
  $' && c.shared == shared {' \
  $' { // mutated: the switch does not count (#2385 fixture)' \
  "$RELAY_PKG" \
  "TestPublishControllerSharesHistoryByDefault" \
  'no new connection within'

# ── Phase 2 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "D1 sending to a relay that does not take it reddens its test" \
  "$FORWARDER_GO" \
  $'\tif !ack.UsageLog {' \
  $'\tif false { // mutated: sent to any relay (#2385 fixture)' \
  "$RELAY_PKG" \
  "TestForwarderSendsNoUsageLog" \
  'want daemon_snapshot and live events only'

assert_go_test_goes_red \
  "D2 sending the log in one go reddens the live-event test" \
  "$FORWARDER_GO" \
  $'\t\t\ttimer.Reset(wait)\n' \
  $'\t\t\tfor wait == 0 { // mutated: the whole log first (#2385 fixture)\n\t\t\t\tvar err error\n\t\t\t\tif wait, err = f.sendUsageLog(conn, usage); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t}\n\t\t\ttimer.Reset(wait)\n' \
  "$RELAY_PKG" \
  "TestForwarderSendsLiveFramesBetweenParts" \
  'the live event came only after the whole log'

assert_go_test_goes_red \
  "D3 not telling the relay about a failed read reddens its test" \
  "$SENDER_GO" \
  $'return &UsageLog{Type: MsgUsageLog, Start: true}, err' \
  $'return nil, err // mutated: the relay keeps what it has (#2385 fixture)' \
  "$RELAY_PKG" \
  "TestForwarderReopensUsageLogAfterError" \
  'after the error the relay got'

assert_go_test_goes_red \
  "D4 reading a line without its end reddens the each-row-once test" \
  "$READER_GO" \
  $'\t\tif err == io.EOF {\n' \
  $'\t\tif err == io.EOF {\n\t\t\tmark.offset += int64(len(line)) // mutated: half a line counts as read (#2385 fixture)\n' \
  "$FILES_PKG" \
  "TestUsageLogReaderReturnsEachRowOnce" \
  'want 1 2 3 44 5|11|21'

assert_go_test_goes_red \
  "D5 ignoring the identity of a file reddens the rewritten-log test" \
  "$READER_GO" \
  $'return os.SameFile(m.file, now) && now.Size() >= m.offset' \
  $'return now.Size() >= m.offset // mutated: identity ignored (#2385 fixture)' \
  "$FILES_PKG" \
  "TestUsageLogReaderNoticesARewrittenLog" \
  'want ErrUsageLogRewritten'

assert_go_test_goes_red \
  "D6 a new column of the cost log reddens the column list" \
  "$TRACKER_GO" \
  $'type snapshotRow struct {\n' \
  $'type snapshotRow struct {\n\tMutatedColumn string `json:"mutated,omitempty"` // mutated (#2385 fixture)\n' \
  "$FILES_PKG" \
  "TestUsageRowHasEveryColumn" \
  'snapshotRow.MutatedColumn: shared=false, listed as not shared=false'

# ── Phase 3 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "R1 showing a half-sent log as complete reddens the missing-machines test" \
  "$STORE_GO" \
  $'\tcase !l.complete:' \
  $'\tcase false: // mutated: half a log counts (#2385 fixture)' \
  "$HUB_PKG" \
  "TestRelayHistoryNamesMissingMachines" \
  'd-half: state "included", want "loading"'

assert_go_test_goes_red \
  "R2 adding a log that is opened again to the old one reddens its test" \
  "$STORE_GO" \
  $'\tif frame.Start {\n\t\ts.clearLocked(l)\n' \
  $'\tif frame.Start {\n\t\tif !l.started { // mutated: the old rows stay (#2385 fixture)\n\t\t\ts.clearLocked(l)\n\t\t}\n' \
  "$HUB_PKG" \
  "TestUsageStoreOpensALogAgain" \
  'for new only'

assert_go_test_goes_red \
  "R3 one set of rows for two connections reddens the second-connection test" \
  "$STORE_GO" \
  $'\tm.links = append(m.links, l)\n\treturn l' \
  $'\tif len(m.links) > 0 {\n\t\treturn m.links[0] // mutated: both connections share their rows (#2385 fixture)\n\t}\n\tm.links = append(m.links, l)\n\treturn l' \
  "$HUB_PKG" \
  "TestRelayHistorySecondConnectionDoesNotDouble" \
  'the relay still does not say "the new connection starts empty"'

assert_go_test_goes_red \
  "R4 keeping the rows of an ended connection reddens its test" \
  "$STORE_GO" \
  $'\ts.clearLocked(l)\n\tm := s.workspaces' \
  $'\tm := s.workspaces' \
  "$HUB_PKG" \
  "TestRelayHistoryDropsRowsWithTheConnection" \
  'after the only connection ended, want 0'

assert_go_test_goes_red \
  "R5 counting the rows of a withdrawn token reddens its test" \
  "$STORE_GO" \
  $'\t\t\tif !revoked(l.tokenID) {' \
  $'\t\t\tif true { // mutated: a withdrawn token counts (#2385 fixture)' \
  "$HUB_PKG" \
  "TestRelayHistoryDropsRowsWithTheConnection" \
  'with a revoked token: state "included", want offline'

assert_go_test_goes_red \
  "R6 no limit for one machine reddens the limits test" \
  "$STORE_GO" \
  $'l.size > s.limits.rowsPerMachine || s.size' \
  $'/* mutated (#2385 fixture) */ s.size' \
  "$HUB_PKG" \
  "TestUsageStoreLimits" \
  'over the limit: state'

assert_go_test_goes_red \
  "R7 no limit for the relay reddens the limits test" \
  "$STORE_GO" \
  $'l.size > s.limits.rowsPerMachine || s.size > s.limits.rowsPerRelay' \
  $'l.size > s.limits.rowsPerMachine /* mutated (#2385 fixture) */' \
  "$HUB_PKG" \
  "TestUsageStoreLimits" \
  'the machine that went over: state'

assert_go_test_goes_red \
  "R8 not counting long names reddens the limits test" \
  "$STORE_GO" \
  $' + (nameBytes+usageRowBytes-1)/usageRowBytes' \
  $' + 0*nameBytes // mutated: names are free (#2385 fixture)' \
  "$HUB_PKG" \
  "TestUsageStoreLimits" \
  'one row with a name as long as 100 rows'

assert_go_test_goes_red \
  "R9 skipping a damaged part reddens its test" \
  "$STORE_GO" \
  $'\tif err != nil {\n\t\ts.clearLocked(l)\n' \
  $'\tif err != nil { // mutated: the rest still counts (#2385 fixture)\n' \
  "$HUB_PKG" \
  "TestUsageStoreRefusesDamagedParts" \
  'want loading: rows are missing'

assert_go_test_goes_red \
  "R10 dropping a machine that left reddens the missing-machines test" \
  "$STORE_GO" \
  $'\tm.lastContact = s.now()\n' \
  $'\tm.lastContact = s.now()\n\tif len(m.links) == 0 {\n\t\tdelete(s.workspaces[l.workspace], l.daemonID) // mutated (#2385 fixture)\n\t}\n' \
  "$HUB_PKG" \
  "TestRelayHistoryNamesMissingMachines" \
  'the relay still does not say "d-gone offline"'

assert_go_test_goes_red \
  "R11 writing the rows to the data folder reddens the never-on-disk test" \
  "$SERVE_GO" \
  $'\tstop := make(chan struct{})\n\tif store != nil {\n' \
  $'\tgo func() { // mutated: names on disk (#2385 fixture)\n\t\tfor range time.Tick(time.Millisecond) {\n\t\t\tfor _, m := range h.usage.list("", h.revoked) {\n\t\t\t\tfor name := range m.logs {\n\t\t\t\t\t_ = os.WriteFile(filepath.Join(ddir, "usage.txt"), []byte(name), 0o600)\n\t\t\t\t}\n\t\t\t}\n\t\t}\n\t}()\n\tstop := make(chan struct{})\n\tif store != nil {\n' \
  "$HUB_PKG" \
  "TestRelayHistoryIsNeverOnDisk" \
  'contains the project name'

assert_go_test_goes_red \
  "R12 writing the rows to the log reddens the never-on-disk test" \
  "$HUB_GO" \
  $'\t\th.usage.take(link, u, err)' \
  $'\t\tlog.Printf("%s", data) // mutated (#2385 fixture)\n\t\th.usage.take(link, u, err)' \
  "$HUB_PKG" \
  "TestRelayHistoryIsNeverOnDisk" \
  'the relay'\''s log contains the project name'

# ── Phase 4 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "A1 answering every caller from one workspace reddens the isolation test" \
  "$STORE_GO" \
  $'s.list(workspace, revoked)' \
  $'s.list("ws-b", revoked) /* mutated: one workspace for all (#2385 fixture) */' \
  "$HUB_PKG" \
  "TestRelayHistoryOneWorkspaceNeverSeesAnother" \
  'of another workspace'

assert_go_test_goes_red \
  "A2 opening the route without a token reddens the route test" \
  "$SERVE_GO" \
  $'requireToken(services.store, handleHistory(h))' \
  $'handleHistory(h) /* mutated (#2385 fixture) */' \
  "$HUB_PKG" \
  "TestRelayHistoryRoute" \
  'want 401'

assert_go_test_goes_red \
  "A3 answering any website reddens the origins test" \
  "$HANDLER_GO" \
  $'\t\t\tif !h.upgrader.CheckOrigin(r) {' \
  $'\t\t\tif false { // mutated: any website (#2385 fixture)' \
  "$HUB_PKG" \
  "TestRelayHistoryOrigins" \
  'want 403 without one'

assert_go_test_goes_red \
  "A4 ignoring an unknown parameter reddens the route test" \
  "$BY_MACHINE_GO" \
  $'\t\tif !byMachineParams[name] {' \
  $'\t\tif !byMachineParams[name] && false { // mutated: ignored (#2385 fixture)' \
  "$HUB_PKG" \
  "TestRelayHistoryRoute" \
  'want 400 naming'

assert_go_test_goes_red \
  "A5 answering any chart reddens the route test" \
  "$BY_MACHINE_GO" \
  $'\tif !slices.Contains(usageCharts, chart) {' \
  $'\tif !slices.Contains(usageCharts, chart) && false { // mutated: any chart (#2385 fixture)' \
  "$HUB_PKG" \
  "TestRelayHistoryRoute" \
  'want 400 naming'

if [[ $fails -gt 0 ]]; then
  echo "relay-history-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "relay-history-mutations: ok"
