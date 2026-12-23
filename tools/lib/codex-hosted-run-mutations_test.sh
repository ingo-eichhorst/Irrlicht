#!/usr/bin/env bash
# codex-hosted-run-mutations_test.sh — committed mutation fixture for the rig's
# handling of codex's background server (#2233): each rule is removed and the
# named test must go red with the named message.
#
#   app-server.sh (replaydata/agents/codex/app-server_test.sh):
#     1. a server that was there before the run is stopped too;
#     2. only the server is stopped, its updater stays;
#     3. a reused PID in a stale pid file is taken for a server;
#     4. a server that will not stop is not reported;
#    12. the operator's own home is pinned to the run's version;
#    13. a home with a server from before the run is pinned.
#   session-versions.sh (same test):
#     5. a rollout with no header is no failure.
#   curate-lifecycle-fixture.sh (tools/lib/curate-hosted-presession_test.sh):
#     6. the TUI's row is not looked up;
#     7. rows of other folders are taken;
#     8. rows of other agents are taken;
#     9. rows that never became a session are taken;
#    10. the server's retraction is kept;
#    11. the rule applies to every agent.
# The nightly's half (session_versions) is in nightly-mutations_test.sh.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="codex-hosted-run-mutations"
# shellcheck source=tools/lib/mutation-assert.sh
. "$DIR/mutation-assert.sh"

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean tree" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then exit 1; fi
  exit 0
fi

fails=0
SERVER_SH="replaydata/agents/codex/app-server.sh"
VERSIONS_SH="replaydata/agents/codex/session-versions.sh"
CURATE_SH="tools/curate-lifecycle-fixture.sh"

# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
LOCK_TEST="replaydata/agents/codex/app-server_test.sh"
assert_mutation_is_red "1. a server from before the run is stopped" "$SERVER_SH" \
  $'    CODEX_SERVER_FOREIGN=1\n' $'    CODEX_SERVER_FOREIGN=0\n' \
  "FAIL: the server still runs"
assert_mutation_is_red "2. the updater is left running" "$SERVER_SH" \
  'for name in daemon-updater daemon; do' 'for name in daemon; do' \
  "FAIL: the updater is gone"
assert_mutation_is_red "3. a reused PID is taken for a server" "$SERVER_SH" \
  $'    [[ "$cmd" == *"/app-server-daemon/"*" app-server "* ]] || continue\n' '' \
  "FAIL: a reused PID"
assert_mutation_is_red "4. a server that will not stop is not reported" "$SERVER_SH" \
  $'<<<"$pids")" >&2\n      return 1' $'<<<"$pids")" >&2\n      return 0' \
  "FAIL: with exit 1"
assert_mutation_is_red "12. the operator's own home is pinned" "$SERVER_SH" \
  '"$(cd "$HOME/.codex" 2>/dev/null && pwd -P)" ]]; then' '"never" ]]; then' \
  "FAIL: never in the operator's own home"
assert_mutation_is_red "13. a home with a server from before the run is pinned" "$SERVER_SH" \
  $'[[ -n "$home" && "$CODEX_SERVER_FOREIGN" == 0 ]] || return 0\n  if' $'[[ -n "$home" ]] || return 0\n  if' \
  "FAIL: never beside a server from before the run"
assert_mutation_is_red "5. a rollout with no header is no failure" "$VERSIONS_SH" \
  $'[[ -n "$out" ]] || {' $'true || {' \
  "FAIL: no header fails"

# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
LOCK_TEST="tools/lib/curate-hosted-presession_test.sh"
assert_mutation_is_red "6. the TUI's row is not looked up" "$CURATE_SH" \
  $'if [[ "$ADAPTER" == codex && -n "${IRRLICHT_RUN_CWD:-}"' $'if [[ -n "" && -n "${IRRLICHT_RUN_CWD:-}"' \
  "FAIL: a hosted session gets the row of its own TUI"
assert_mutation_is_red "7. rows of other folders are taken" "$CURATE_SH" \
  'select(in_run and (' 'select((' \
  "FAIL: a hosted session gets the row of its own TUI: got [proc-500 proc-61612]"
assert_mutation_is_red "8. rows of other agents are taken" "$CURATE_SH" \
  'select(in_run and (.adapter | isin($adapters))' 'select(in_run' \
  "FAIL: a hosted session gets the row of its own TUI: got [proc-61612 proc-700]"
assert_mutation_is_red "9. rows that never became a session are taken" "$CURATE_SH" \
  $'\n                              and (.session_id | isin($handed))' '' \
  "FAIL: a hosted session gets the row of its own TUI: got [proc-61612 proc-800]"
assert_mutation_is_red "10. the server's retraction is kept" "$CURATE_SH" \
  'select(.kind != "transcript_removed" and (.session_id | isin($hosts)))' 'select(.session_id | isin($hosts))' \
  "FAIL: the server's retraction no longer opens the recording"
assert_mutation_is_red "11. the rule applies to every agent" "$CURATE_SH" \
  $'if [[ "$ADAPTER" == codex && ' 'if [[ ' \
  "FAIL: another agent's recording keeps the PID scan's result: got [proc-61612]"

if [[ $fails -gt 0 ]]; then echo "$NAME: $fails FAILED"; exit 1; fi
echo "$NAME: ALL PASS"
