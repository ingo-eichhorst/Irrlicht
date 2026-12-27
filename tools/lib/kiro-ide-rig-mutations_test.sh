#!/usr/bin/env bash
# kiro-ide-rig-mutations_test.sh — committed mutation fixture for what #2192
# changed in the shared recording rig: run-cell.sh's cleaning step,
# promote-recording.sh's check, the kiro-ide home row, the hook wait's shortcut
# for an adapter without hooks, righome's NoHooks, and session.json's way into a
# recording and its replay. Each row takes one guard away and requires the test
# that watches it to go red with the named message.
#
# The rows for agent_preflight's kiro-ide arm are in
# agent-preflight-mutations_test.sh.

set -uo pipefail

# shellcheck disable=SC2034  # read by the file sourced below
NAME="kiro-ide-rig-mutations"
# shellcheck source=kiro-ide-mutations.sh
source "$(cd "$(dirname "$0")" && pwd)/kiro-ide-mutations.sh"

assert_red "run-cell: a refused recording is graded" "$SCRIPTS/run-cell.sh" \
  $'refused the staged recording; its reasons are above" >&2\n      exit 1' $'refused the staged recording; its reasons are above" >&2' \
  "FAIL: a refused one stops the run" "bash $SCRUB_TEST"
assert_red "promote: a raw recording let through" tools/promote-recording.sh \
  $'names what is left" >&2\n  exit 1' $'names what is left" >&2' \
  "FAIL: a raw recording is not promoted" "bash $SCRUB_TEST"
assert_red "agent-home: kiro-ide on the operator's store" "$SCRIPTS/lib/agent-home.sh" \
  $'\nkiro-ide KIRO_HOME default\n' $'\nkiro-ide KIRO_HOME optin\n' \
  "FAIL: kiro-ide unset → exported to the staging default" "bash $SCRIPTS/lib/agent-home_test.sh"
WAIT="$SCRIPTS/lib/hook-install-wait.sh"
WAIT_TEST="bash tools/lib/hook-install-wait_test.sh"
assert_red "hook wait: skipped whatever the daemon says" "$WAIT" \
  'all(.[]; .key != "hooks")' 'true' \
  "FAIL: kiro-ide: with a hooks permission it waits, and refuses" "$WAIT_TEST"
assert_red "hook wait: another adapter's answer taken" "$WAIT" \
  'any(.agents[]; .name == $a and ' 'any(.agents[]; ' \
  "FAIL: kiro-ide: another adapter's answer does not count" "$WAIT_TEST"
assert_red "hook wait: an empty list taken for no hooks" "$WAIT" \
  '(.permissions | length > 0 and all' '(.permissions | all' \
  "FAIL: kiro-ide: a list without any permission does not count" "$WAIT_TEST"
assert_red "righome: an unresolved install taken for no hooks" tools/onboarding-factory/internal/righome/righome.go \
  '(len(all.Hooks) == 0) != all.NoHooks' 'false' \
  "--- FAIL:" "go test ./tools/onboarding-factory/internal/righome/ -count=1"

CURATE_TEST="bash tools/lib/curate-kiro-session_test.sh"
assert_red "curate: session.json left behind" tools/curate-lifecycle-fixture.sh \
  '[[ "$ADAPTER" != "kiro-ide" ]] || SIDECAR_SRC=' '[[ "$ADAPTER" == "$ADAPTER" ]] || SIDECAR_SRC=' \
  "FAIL: kiro-ide: session.json is staged as transcript.json" "$CURATE_TEST"
assert_red "curate: another adapter's session.json taken" tools/curate-lifecycle-fixture.sh \
  '[[ "$ADAPTER" != "kiro-ide" ]] || SIDECAR_SRC=' 'SIDECAR_SRC=' \
  "FAIL: another adapter: its session.json is left alone" "$CURATE_TEST"
KIROV3="core/adapters/inbound/agents/kirov3"
assert_red "replay: session.json under another name" "$KIROV3/replaystore.go" \
  'filepath.Join(tmpDir, MetaFilename)' 'filepath.Join(tmpDir, stagedMetaFilename)' \
  "--- FAIL: TestReplay_ReadsTheRecordedSessionJSON/with_session.json" "go test ./$KIROV3/ -run Replay -count=1"
assert_red "replay: an unreadable sidecar taken for none" "$KIROV3/replaystore.go" \
  'if errors.Is(err, fs.ErrNotExist) {' 'if errors.Is(err, fs.ErrNotExist) || err != nil {' \
  "--- FAIL: TestStageReplayStore_UnreadableSidecar" "go test ./$KIROV3/ -run Replay -count=1"
SUMMARY_TEST="go test ./tools/onboarding-factory/cmd/replay/ -run TestFinalizeSummaryDirectContext -count=1"
assert_red "summary: the context fill dropped" tools/onboarding-factory/cmd/replay/metrics.go \
  'adapter == kiroide.AdapterName && lastMetrics.TotalTokens == 0' 'adapter == kiroide.AdapterName && lastMetrics.TotalTokens < 0' \
  "--- FAIL: TestFinalizeSummaryDirectContext/kiro-ide_surfaces" "$SUMMARY_TEST"
assert_red "summary: a table-derived fill taken for Kiro's" tools/onboarding-factory/cmd/replay/metrics.go \
  'adapter == kiroide.AdapterName && lastMetrics.TotalTokens == 0' 'adapter == kiroide.AdapterName' \
  "--- FAIL: TestFinalizeSummaryDirectContext/kiro-ide_leaves" "$SUMMARY_TEST"

finish
