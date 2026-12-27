#!/usr/bin/env bash
# kiro-ide-rig-mutations_test.sh — committed mutation fixture for what #2192
# changed in the shared recording rig: run-cell.sh's cleaning step,
# promote-recording.sh's check, the kiro-ide home row, the hook wait's shortcut
# for an adapter without hooks, and righome's NoHooks. Each row takes one guard
# away and requires the test that watches it to go red with the named message.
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

finish
