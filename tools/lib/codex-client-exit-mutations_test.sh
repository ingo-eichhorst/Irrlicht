#!/usr/bin/env bash
# codex-client-exit-mutations_test.sh — committed mutation fixture for #2233: a
# codex root hosted by the shared app-server ends when the TUI it belongs to
# exits.
#
# WHY THIS FILE EXISTS. The red-first tests show that the root ends. The rest of
# the change decides when it must NOT end, or must not be recorded for a TUI at
# all, and those tests pass without the change too. Each mutation below breaks
# one guard and requires the named test to go red with the named message:
#
#   1. the watcher's exit does not reach a client's roots → the state table's
#      ready row goes red: the root stays.
#   2. the sweep does not look at them → the sweep test goes red: a root whose
#      turn outlived its TUI stays.
#   3. a working root ends too → the state table's working row goes red.
#   4. no other TUI is considered → the row with a TUI that has no session of
#      its own goes red: a session that TUI shows is removed.
#   5. a TUI scan that failed reads as "none left" → the failed-scan test goes
#      red.
#   6. a record is trusted from the start → the row with a root that has just
#      started goes red: a TUI that moved on with /new counts as busy.
#   7. a record for an ended session still counts → its row goes red.
#   8. /new with two TUIs records the first → its row goes red: a guess.
#   9. a retired pre-session is believed without asking the host → the row for a
#      host without TUIs goes red: a VS Code session ends with a neighbour's TUI.
#  10. a failed scan at the start reads as its partial answer → its row goes red.
#  11. the TUI is watched under the root's id → the row for a retired pre-session
#      goes red: HandleWatcherExit would end the root whatever its state.
#  12. a live record gives way to a guess → the live-TUI lock goes red.
#  13. a deleted root keeps its record → the reopened-root lock goes red.
#  14. any process counts as the host → the row for a root bound to a process
#      that hosts nothing goes red.
#  15. a subagent counts as a root → the subagent row goes red.
#  16. codex lists TUIs for an app-server that does not listen → the VS Code row
#      of the codex table goes red.
#  17. codex takes an unreadable host argv for "no TUIs" → its row goes red.
#  18. agents.ClientPIDs projects no adapter → the opt-in pin goes red.
#  19. codex declares no ClientPIDs → the same pin goes red.
#
# Not covered: the startup_permissions.go line that passes agents.ClientPIDs to
# SetClientPIDs is reached by no test, like its SetLauncherPIDs neighbour. It
# was run: with the real daemon a TUI's exit ended its root 0.2 s later on codex
# 0.180.0, and the `session-end` scenario passed its grading (2026-12-23).
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on codex-tui-launcher-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: codex-client-exit-mutations — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: codex-client-exit-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "codex-client-exit-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/codex-client-exit-mutations_test.sh" >&2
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
    bash -c "go test $pkg -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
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
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard. A fixture that"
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

SERVICES="./core/application/services/"
CODEX="./core/adapters/inbound/agents/codex/"
PM_EXIT_FILE="core/application/services/pid_manager_exit.go"
PM_LIVENESS_FILE="core/application/services/pid_manager_liveness.go"
CLIENTS_FILE="core/application/services/pid_manager_clients.go"
LAUNCHER_FILE="core/adapters/inbound/agents/codex/launcher.go"
STATES='^TestHandleWatcherExit_HostedCodexRootByState$'
OTHERS='^TestHandleWatcherExit_KeepsAHostedCodexRootAnotherTUIMayShow$'
RECORDS='^TestDiscoverPIDWithRetry_RecordsAHostedCodexRootsTUI$'

# 1
assert_go_test_goes_red \
  "the watcher exit skipping the roots of a client" \
  "$PM_EXIT_FILE" \
  $'\tpm.endRootsOfClient(pid, reason)\n' \
  '' \
  "$SERVICES" \
  "$STATES/^ready\$" \
  "after the TUI's exit: session codex-client-root present = true, want false"

# 2
assert_go_test_goes_red \
  "the sweep skipping roots whose client is gone" \
  "$PM_LIVENESS_FILE" \
  'if pm.endClientlessRoots() {' \
  'if false {' \
  "$SERVICES" \
  '^TestCheckPIDLiveness_EndsAHostedCodexRootWhoseTUIIsGone$' \
  "sweep after the turn: session codex-client-root present = true, want false"

# 3
assert_go_test_goes_red \
  "a working root ended with its client" \
  "$CLIENTS_FILE" \
  'if ok && root.state == session.StateWorking {' \
  'if _ = session.StateWorking; false {' \
  "$SERVICES" \
  "$STATES/^working\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 4
assert_go_test_goes_red \
  "a client's exit ignoring the other clients" \
  "$CLIENTS_FILE" \
  'return c != exited && !busy[c]' \
  'return c != exited && !busy[c] && false' \
  "$SERVICES" \
  "$OTHERS/^a_TUI_with_no_session_of_its_own\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 5
assert_go_test_goes_red \
  "a failed client scan read as none left" \
  "$CLIENTS_FILE" \
  $'\t\treturn false, err\n' \
  $'\t\treturn false, nil\n' \
  "$SERVICES" \
  '^TestHandleWatcherExit_FailedTUIScanKeepsAHostedCodexRootUntilASweepCanLook$' \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 6
assert_go_test_goes_red \
  "a client's record trusted from the start" \
  "$CLIENTS_FILE" \
  'if time.Since(root.firstSeen) > clientMoveWindow {' \
  'if time.Since(root.firstSeen) > 0*clientMoveWindow {' \
  "$SERVICES" \
  "$OTHERS/^a_TUI_with_its_own_session,_root_just_started\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 7
assert_go_test_goes_red \
  "a record for an ended session still counting" \
  "$CLIENTS_FILE" \
  'if _, ok := pm.rootInfo(id); ok && id != sessionID {' \
  'if id != sessionID {' \
  "$SERVICES" \
  "$OTHERS/^a_TUI_whose_session_has_ended\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 8
assert_go_test_goes_red \
  "a guess between two clients" \
  "$CLIENTS_FILE" \
  'if len(clients) != 1 || pm.IsPIDAlive(pm.clientOf(sessionID)) {' \
  'if len(clients) == 0 || pm.IsPIDAlive(pm.clientOf(sessionID)) {' \
  "$SERVICES" \
  "$RECORDS/^new_session_with_two_TUIs\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 9
assert_go_test_goes_red \
  "a retired pre-session believed without the host" \
  "$CLIENTS_FILE" \
  'if !slices.Contains(clients, client) {' \
  'if false {' \
  "$SERVICES" \
  "$RECORDS/^the_host_has_no_TUIs\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 10
assert_go_test_goes_red \
  "a failed scan at the start read as its answer" \
  "$CLIENTS_FILE" \
  $'(root.cwd, root.pid)\n\tif err != nil {\n\t\treturn\n\t}\n' \
  $'(root.cwd, root.pid)\n\t_ = err\n' \
  "$SERVICES" \
  "$RECORDS/^the_scan_fails\$" \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 11
assert_go_test_goes_red \
  "the client watched under the id of its root" \
  "$CLIENTS_FILE" \
  'pm.pw.Watch(client, fmt.Sprintf("proc-%d", client))' \
  'pm.pw.Watch(client, sessionID)' \
  "$SERVICES" \
  "$RECORDS/^retired_its_pre-session\$" \
  "the TUI is watched as \"codex-client-root\""

# 12
assert_go_test_goes_red \
  "a live record giving way to a guess" \
  "$CLIENTS_FILE" \
  'if len(clients) != 1 || pm.IsPIDAlive(pm.clientOf(sessionID)) {' \
  'if len(clients) != 1 {' \
  "$SERVICES" \
  '^TestDiscoverPIDWithRetry_KeepsAHostedCodexRootsLiveTUI$' \
  "after the other TUI's exit: session codex-client-root present = false, want true"

# 13
assert_go_test_goes_red \
  "a deleted root keeping its record" \
  "$PM_EXIT_FILE" \
  $'\tpm.unlinkClient(s.SessionID)\n' \
  '' \
  "$SERVICES" \
  '^TestCheckPIDLiveness_ReopenedCodexRootIsNotEndedByItsOldTUI$' \
  "sweep after it was opened again: session codex-client-root present = false, want true"

# 14
assert_go_test_goes_red \
  "any process counting as the host" \
  "$CLIENTS_FILE" \
  'return root, pm.onSessionHost(root.adapter, root.pid)' \
  'return root, true' \
  "$SERVICES" \
  "$RECORDS/^bound_to_a_process_that_hosts_nothing\$" \
  "looked for TUIs 1 times"

# 15
assert_go_test_goes_red \
  "a subagent counting as a root" \
  "$CLIENTS_FILE" \
  'if err != nil || s == nil || s.ParentSessionID != "" {' \
  'if err != nil || s == nil {' \
  "$SERVICES" \
  '^TestHandleWatcherExit_EndsOnlyRootsOfAdaptersWithClients$/^subagent$' \
  "after the TUI's exit: session codex-client-root present = false, want true"

# 16
assert_go_test_goes_red \
  "codex.ClientPIDs for an app-server that does not listen" \
  "$LAUNCHER_FILE" \
  'if !listensForClients(argv) {' \
  'if false {' \
  "$CODEX" \
  '^TestClientPIDs$/^VS_Code_extension' \
  "scanned for TUIs = true, want false"

# 17
assert_go_test_goes_red \
  "codex.ClientPIDs reading an unreadable host as no TUIs" \
  "$LAUNCHER_FILE" \
  $'if len(argv) == 0 {\n\t\treturn nil, fmt.Errorf(' \
  $'if false {\n\t\treturn nil, fmt.Errorf(' \
  "$CODEX" \
  '^TestClientPIDs$/^unreadable_host_argv$' \
  "--- FAIL: TestClientPIDs/unreadable_host_argv"

# 18
assert_go_test_goes_red \
  "agents.ClientPIDs projecting no adapter" \
  "core/adapters/inbound/agents/maps.go" \
  'if a.Process.ClientPIDs != nil {' \
  'if false && a.Process.ClientPIDs != nil {' \
  "./core/adapters/inbound/agents/" \
  '^TestClientPIDs_OptInSet$' \
  "client PIDs = [], want [codex]"

# 19
assert_go_test_goes_red \
  "codex without a ClientPIDs declaration" \
  "core/adapters/inbound/agents/codex/agent.go" \
  $'\t\t\tClientPIDs: ClientPIDs,\n' \
  '' \
  "./core/adapters/inbound/agents/" \
  '^TestClientPIDs_OptInSet$' \
  "client PIDs = [], want [codex]"

if [[ $fails -gt 0 ]]; then
  echo "codex-client-exit-mutations: $fails FAILED"
  exit 1
fi
echo "codex-client-exit-mutations: ALL PASS"
