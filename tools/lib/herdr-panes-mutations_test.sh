#!/usr/bin/env bash
# herdr-panes-mutations_test.sh — committed mutation fixtures for issue #2373.
#
# #2373 lets the daemon take labels from herdr panes and write a session's state
# to them. What keeps both honest (the permissions, the closed list of reasons,
# the socket confinement, the time to live, the split of a session's cost between
# two owners) is new, so it has no "before the fix" to run red. Each mutation
# below removes one of them and requires a named test to fail with a named
# message.
#
# tools/mutate.sh owns the mechanics (exact-once anchor, byte-for-byte restore)
# and this file must not re-improvise them.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME=herdr-panes-mutations

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $1 not found" >&2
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
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean tree" >&2
  echo "  for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass)" >&2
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
    echo "FAIL: $label — mutate.sh refused (exit $rc). A stale or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — not that the guard is fine."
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
  # The red line itself, so a run's log shows what failed and not only that
  # something did.
  grep -F -- "$want" <<<"$out" | head -1 | sed 's/^[[:space:]]*/      red: /'
  return 0
}

# ── The permissions ───────────────────────────────────────────────────────────
assert_go_test_goes_red \
  "reading labels without the permission" \
  "core/application/services/panelabelsweep.go" \
  $'if len(s.deps.Prefixes) > 0 && s.deps.Granted() {' \
  $'if len(s.deps.Prefixes) > 0 {' \
  "./core/application/services/" "TestPaneLabelSweep" \
  "asked herdr without the permission"

assert_go_test_goes_red \
  "writing state without the permission" \
  "core/application/services/panestatereporter.go" \
  $'\tif !r.deps.Granted() {\n' \
  $'\tif false {\n' \
  "./core/application/services/" "TestPaneStateNeedsThePermission" \
  "without the permission herdr gets"

assert_go_test_goes_red \
  "the state permission opening the labels" \
  "core/cmd/irrlichd/herdrpanes.go" \
  $'PermissionKeyPaneLabels)' \
  $'PermissionKeyPaneState)' \
  "./core/cmd/irrlichd/" "TestDaemonReadsNoLabelsUnlessGranted/only_the_other" \
  "the daemon asked herdr for the panes"

assert_go_test_goes_red \
  "the labels permission opening the state" \
  "core/cmd/irrlichd/herdrpanes.go" \
  $'PermissionKeyPaneState)' \
  $'PermissionKeyPaneLabels)' \
  "./core/cmd/irrlichd/" "TestDaemonWritesNothingToHerdrUnlessGranted/only_the_other" \
  "the daemon reported"

assert_go_test_goes_red \
  "grant-all mode answering the state permission" \
  "core/adapters/inbound/agents/processlifecycle/herdrtokens_permission.go" \
  $'\t\t\tKind:                  permission.KindModify,\n\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tKind:                  permission.KindModify,\n' \
  "./core/cmd/irrlichd/" "TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll" \
  "permissions requiring an explicit grant"

# ── What may be written, and where ────────────────────────────────────────────
assert_go_test_goes_red \
  "a report carrying an error class the agent made up" \
  "core/application/services/panestate_tokens.go" \
  $'reason, ok := errorReasons[st.Metrics.SessionError.Class]; ok {' \
  $'reason, ok := st.Metrics.SessionError.Class, true; ok {' \
  "./core/cmd/irrlichd/" "TestDaemonShowsTheStateOnTheHerdrPane" \
  "a report has text of the session in it"

assert_go_test_goes_red \
  "talking to a socket outside herdr's directory" \
  "core/adapters/inbound/agents/processlifecycle/herdrtokens.go" \
  $'\treturn slices.Contains(herdrControlSockets(), path) && isSocketFile(path)\n' \
  $'\treturn isSocketFile(path)\n' \
  "./core/adapters/inbound/agents/processlifecycle/" "TestHerdrTokensOnlyInHerdrsDirectory" \
  "wrote to"

assert_go_test_goes_red \
  "following a link to another socket" \
  "core/adapters/inbound/agents/processlifecycle/herdrtokens.go" \
  $'info, err := os.Lstat(path)' \
  $'info, err := os.Stat(path)' \
  "./core/adapters/inbound/agents/processlifecycle/" "TestHerdrTokensOnlyInHerdrsDirectory" \
  "a link and a plain file count as a herdr server"

assert_go_test_goes_red \
  "taking over the names irrlicht writes itself" \
  "core/domain/session/refs.go" \
  $'if strings.HasPrefix(prefix, RefReservedPrefix) || strings.HasPrefix(RefReservedPrefix, prefix) {' \
  $'if false {' \
  "./core/domain/session/" "Ref" \
  "want ok false"

assert_go_test_goes_red \
  "sending a request without params" \
  "core/adapters/inbound/agents/processlifecycle/herdrpane.go" \
  $'\tif params == nil {\n\t\tparams = map[string]any{}\n\t}\n' \
  $'' \
  "./core/adapters/inbound/agents/processlifecycle/" "TestHerdrPaneTokens" \
  "want both panes and the token of the first"

# ── Time ──────────────────────────────────────────────────────────────────────
assert_go_test_goes_red \
  "renewing too late for one lost report" \
  "core/application/services/panestatereporter.go" \
  $'paneStateRenewal = 20 * time.Second' \
  $'paneStateRenewal = 50 * time.Second' \
  "./core/application/services/" "TestPaneStateIsRenewedInTime" \
  "so one lost report ends a token"

assert_go_test_goes_red \
  "reporting every change of a burst" \
  "core/application/services/panestatereporter.go" \
  $'paneStateInterval = time.Second' \
  $'paneStateInterval = 20 * time.Millisecond' \
  "./core/cmd/irrlichd/" "TestDaemonShowsTheStateOnTheHerdrPane" \
  "want at least a second"

assert_go_test_goes_red \
  "a token without a time to live" \
  "core/adapters/inbound/agents/processlifecycle/herdrtokens.go" \
  $'"ttl_ms": ttl.Milliseconds(),' \
  $'"ttl_ms": int64(1 << 40),' \
  "./core/cmd/irrlichd/" "TestStateOnThePaneEndsWithTheDaemon" \
  "a minute after the daemon was killed the pane has"

assert_go_test_goes_red \
  "a stop that leaves the tokens" \
  "core/application/services/panestatereporter.go" \
  $'\t\t\tr.removeAll(context.WithoutCancel(ctx))\n' \
  $'' \
  "./core/application/services/" "TestPaneStateRunFollowsPushesAndStops" \
  "after the stop the pane of the other server shows"

assert_go_test_goes_red \
  "a pane that keeps the tokens of a session that ended" \
  "core/application/services/panestatereporter.go" \
  $'\t\t\t_ = r.send(ctx, pane, noPaneTokens(), silent)\n' \
  $'' \
  "./core/application/services/" "TestPaneStateIsOfTheSessionUsagePutsFirst" \
  "with none left there are 0 reports"

# ── Values ────────────────────────────────────────────────────────────────────
assert_go_test_goes_red \
  "showing a cost that may count a subagent twice" \
  "core/application/services/panestatereporter.go" \
  $'parents[st.SessionID] && !session.ExcludesSubagents(st.Metrics)' \
  $'false' \
  "./core/application/services/" "TestPaneStateCountsNoSubagentTwice" \
  "with a subagent there are 0 reports"

assert_go_test_goes_red \
  "summing tokens of which one type was not counted" \
  "core/domain/session/vouched_usage.go" \
  $' || !m.UsageCoverage.ObservesAll() {' \
  $' {' \
  "./core/application/services/" "TestPaneStateSaysOnlyWhatIsKnown" \
  "irr_tokens:1234"

assert_go_test_goes_red \
  "showing a plan window that started over" \
  "core/application/services/panestate_tokens.go" \
  $'if !w.IsSubscriptionAllowance() || over {' \
  $'if _ = over; !w.IsSubscriptionAllowance() {' \
  "./core/application/services/" "TestPaneStateSaysOnlyWhatIsKnown" \
  "irr_quota:95"

# ── The cost of two owners of one session ─────────────────────────────────────
assert_go_test_goes_red \
  "charging the last owner's cost to the next one" \
  "core/application/services/session_detector_refs.go" \
  $'if closeOld && d.costTracker != nil {' \
  $'if false && d.costTracker != nil {' \
  "./core/application/services/" "TestPaneLabelSweep" \
  "USD, want"

assert_go_test_goes_red \
  "history counting other labels' cost as an increase" \
  "core/adapters/outbound/filesystem/cost_series.go" \
  $'\t\t\ts.advance(cv)\n\t\t\treturn\n\t\t}\n\n\t\t// The guards' \
  $'\t\t\treturn\n\t\t}\n\n\t\t// The guards' \
  "./core/application/services/" "TestPaneLabelSweep" \
  "the window says"

assert_go_test_goes_red \
  "a window counting everybody's cost" \
  "core/adapters/outbound/filesystem/cost_refs.go" \
  $'\t\tif !filter.Match(r.Refs) {\n' \
  $'\t\tif false {\n' \
  "./core/application/services/" "TestPaneLabelSweep" \
  "the window says"

assert_go_test_goes_red \
  "a share of the plan going to whoever spends next" \
  "core/adapters/outbound/filesystem/cost_refs.go" \
  $'\t\tif planPrice != nil {\n\t\t\tbefore' \
  $'\t\tif planPrice != nil && filter.Match(r.Refs) {\n\t\t\tbefore' \
  "./core/adapters/outbound/filesystem/" "TestPlanBasis_FollowsTheLabels" \
  "plan window"

assert_go_test_goes_red \
  "a chart without labels answering as if filtered" \
  "core/cmd/irrlichd/history_request.go" \
  $'\tif len(refs) > 0 && !isCostRowChart(chart) {\n' \
  $'\tif false {\n' \
  "./core/cmd/irrlichd/" "TestRefFilterIsRefusedWhereItCannotApply" \
  "chart=agents"

assert_go_test_goes_red \
  "the history answering a filter with everybody's cost" \
  "core/cmd/irrlichd/history_request.go" \
  $'\trefs, refsOK := historyRefFilter(w, q, chart)\n' \
  $'\trefs, refsOK := historyRefFilter(w, q, chart)\n\trefs = nil\n' \
  "./core/cmd/irrlichd/" "TestRefFilterNarrowsTheNumbersOfBothRoutes" \
  'history with "ref=owner_run:one"'

assert_go_test_goes_red \
  "the sessions answering a filter with everybody's cost" \
  "core/cmd/irrlichd/handlers.go" \
  $'\tif len(refs) > 0 {\n\t\tcosts, err := tracker.RefCostsInWindows(' \
  $'\tif false {\n\t\tcosts, err := tracker.RefCostsInWindows(' \
  "./core/cmd/irrlichd/" "TestRefFilterNarrowsTheNumbersOfBothRoutes" \
  'sessions with "ref=owner_run:one"'

assert_go_test_goes_red \
  "a subagent without its parent taking the labels of the next session" \
  "core/application/services/panelabelsweep.go" \
  $'\tif top.ParentSessionID != "" {\n' \
  $'\tif false {\n' \
  "./core/application/services/" "TestPaneLabelSweep_SubagentsHaveTheLabelsOfTheirParent" \
  "the parent is gone"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
