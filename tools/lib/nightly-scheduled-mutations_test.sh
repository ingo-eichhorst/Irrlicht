#!/usr/bin/env bash
# nightly-scheduled-mutations_test.sh — committed mutation fixture for #2231
# phase N3: the due table and the outcome (`of nightly due|outcome`), the lookup
# retry (`of release latest`), the agents' homes (scripts/lib/agent-night-home.sh
# and nightly.sh), the scheduled night (scripts/nightly-scheduled.sh) and its
# entry (tools/nightly-agents-run.sh).
#
# All of it is new, so none of it has a "before the fix" to run red. Each rule is
# protected by removing it and requiring the named test to go red with the named
# message (docs/testing-philosophy.md). nightly-mutations_test.sh is the same for
# the phases before; nightly-mutation-rig.sh holds what the two share.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
fails=0
NAME="nightly-scheduled-mutations"

DUE_GO="tools/onboarding-factory/cmd/of/nightly_due.go"
OUTCOME_GO="tools/onboarding-factory/cmd/of/nightly_outcome.go"
RELEASE_GO="tools/onboarding-factory/cmd/of/release.go"
HOME_SH="tools/onboarding-factory/scripts/lib/agent-night-home.sh"
NIGHTLY_SH="tools/onboarding-factory/scripts/nightly.sh"
SCHED_SH="tools/onboarding-factory/scripts/nightly-scheduled.sh"
RUN_SH="tools/nightly-agents-run.sh"
NIGHTLY_TEST="tools/onboarding-factory/scripts/lib/nightly_test.sh"
SCHED_TEST="tools/onboarding-factory/scripts/lib/nightly-scheduled_test.sh"
RUN_TEST="tools/lib/nightly-agents-run_test.sh"
# shellcheck source=nightly-mutation-rig.sh
source "$DIR/nightly-mutation-rig.sh"

# ── the due table ────────────────────────────────────────────────────────────
DUE='^TestNightlyDue$'
D="--- FAIL: TestNightlyDue/"

assert_go_red "a failed lookup answered skip" "$DUE_GO" \
  $'\t\treturn answer(dueBlocked, "%s", f.Blocked)' $'\t\treturn answer(dueSkip, "%s", f.Blocked)' \
  '^TestNightlyDueBlocks$' "--- FAIL: TestNightlyDueBlocks"
assert_go_red "a single failed lookup answered blocked" "$RELEASE_GO" \
  $'\tlookupTries = 3' $'\tlookupTries = 1' \
  '^TestReleaseLatestTriesAgain$' "--- FAIL: TestReleaseLatestTriesAgain/one_failure" "nightly due: [{Agent:codex Decision:blocked"
assert_go_red "a new version not due a core night" "$DUE_GO" \
  $'\tif h.core == nil && f.Latest != f.Verified {' $'\tif false {' \
  "$DUE" "${D}a_new_version_with_no_night_is_due_a_core_night"
assert_go_red "a night on another version counted" "$DUE_GO" \
  $'onLatest := r.Latest && r.Version == f.Latest' $'onLatest := r.Latest' \
  "$DUE" "${D}a_new_version_tested_only_on_another_version_is_due_a_core_night" "${D}core_nights_of_another_version_do_not_count_towards_the_three"
assert_go_red "a canary night counted as a core night" "$DUE_GO" \
  $'&& len(missingCells(f.Core, r.Cells)) == 0' '' \
  "$DUE" "${D}a_canary_night_does_not_count_as_a_core_night"
assert_go_red "an installed-versions night taken as proof" "$DUE_GO" \
  $'onLatest := r.Latest && ' $'onLatest := ' \
  "$DUE" "${D}an_installed-versions_night_is_no_proof_about_a_version"
assert_go_red "a halted night counted as concluded" "$OUTCOME_GO" \
  $'open || c.Verdict == verdictNotRun || c.Attempts == 0' $'open || c.Attempts == 0' \
  "$DUE" "${D}a_halted_core_night_is_not_concluded" "${D}a_core_night_with_a_NOT_RUN_cell_is_not_concluded"
assert_go_red "a night that never finished counted as concluded" "$OUTCOME_GO" \
  $'o.Concluded = nd.complete && len(cells) > 0' $'o.Concluded = len(cells) > 0' \
  "$DUE" "${D}a_core_night_that_never_finished_is_not_concluded"
assert_go_red "an unexplained red never driven again" "$DUE_GO" \
  $'\tif unexplained && h.nights < maxCoreNights {' $'\tif false {' \
  "$DUE" "${D}a_red_that_was_red_on_the_control_too_is_driven_again,_naming_the_cell" "${D}a_red_without_a_control_is_driven_again"
assert_go_red "an attributed red driven again" "$DUE_GO" \
  $' && !h.core.Drift && ' $' && ' \
  "$DUE" "${D}a_red_that_is_attributed_to_the_version_is_not_driven_again" "${D}one_attributed_red_beside_an_unexplained_one_is_not_driven_again"
assert_go_red "a fourth core night of one version" "$DUE_GO" \
  $'\tif unexplained && h.nights < maxCoreNights {' $'\tif unexplained {' \
  "$DUE" "${D}an_unexplained_red_gets_no_fourth_core_night" "${D}a_core_night_that_was_not_concluded_counts_towards_the_three"
assert_go_red "a red on the verified version driven again" "$DUE_GO" \
  $' && !h.core.Drift && f.Latest != f.Verified' $' && !h.core.Drift' \
  "$DUE" "${D}an_unexplained_red_on_the_verified_version_is_not_driven_again"
assert_go_red "green cells of a spoiled night read as green" "$DUE_GO" \
  $'if why := spoiledReason(nd.meta, ag); why != "" {' $'if why := spoiledReason(nd.meta, ag); false {' \
  "$DUE" "${D}green_cells_of_a_night_whose_login_was_damaged_are_driven_again" "${D}green_cells_of_a_night_whose_ref_moved_are_driven_again" \
  "${D}green_cells_of_a_night_that_changed_replaydata_are_driven_again"
assert_go_red "the canary a day late" "$DUE_GO" \
  $'age >= canaryAfterDays' $'age > canaryAfterDays' \
  "$DUE" "${D}a_run_that_is_seven_days_old_is_due_a_canary"
assert_go_red "no canary for an agent without a run" "$DUE_GO" \
  $'\t\treturn answer(dueCanary, "%s is the verified version, and no' $'\t\treturn answer(dueSkip, "%s is the verified version, and no' \
  "$DUE" "${D}the_verified_version_with_no_run_on_record_is_due_a_canary"
assert_go_red "a night from the future counted" "$DUE_GO" \
  $'\tif start.After(now) {' $'\tif false {' \
  "$DUE" "${D}a_night_dated_in_the_future_is_no_evidence"

# ── a version that still needs its pull request ──────────────────────────────
assert_go_red "a held version not offered" "$DUE_GO" \
  $'\tif h.core != nil && h.core.verdict() != verdictRed && h.probe' $'\tif false && h.probe' \
  "$DUE" "${D}a_night_inside_a_scheduled_night's_directory_counts" "${D}a_scheduled_night_that_held_is_offered_when_a_canary_is_due"
assert_go_red "a held version offered though a later core night was red" "$DUE_GO" \
  $'h.core != nil && h.core.verdict() != verdictRed && h.probe' $'h.core != nil && h.probe' \
  "$DUE" "${D}a_green_canary_run_does_not_make_up_for_a_red_core_night"
assert_go_red "a held version offered though a later canary was red" "$DUE_GO" \
  $' && h.probe.verdict() != verdictRed' $'' \
  "$DUE" "${D}a_red_canary_run_after_it_withdraws_the_offer"
assert_go_red "a run that was not concluded withdraws the offer" "$DUE_GO" \
  $'\t\tif onLatest && r.Concluded {' $'\t\tif onLatest {' \
  "$DUE" "${D}a_red_run_that_was_not_concluded_does_not_withdraw_it"
assert_go_red "a red run of another version withdraws the offer" "$DUE_GO" \
  $'\t\tif onLatest && r.Concluded {' $'\t\tif r.Concluded {' \
  "$DUE" "${D}a_red_run_of_another_version_does_not_withdraw_it"
assert_go_red "the verified version offered" "$DUE_GO" \
  $'h.probe.verdict() != verdictRed && f.Latest != f.Verified {' $'h.probe.verdict() != verdictRed {' \
  "$DUE" "${D}a_scheduled_night_on_the_verified_version_is_not_offered"
assert_go_red "a red scheduled night offered" "$DUE_GO" \
  $'\t\t\t\tif r.verdict() != verdictRed {' $'\t\t\t\tif true {' \
  "$DUE" "${D}nor_is_one_that_a_green_night_by_hand_follows"
assert_go_red "a night by hand withdraws the offer" "$DUE_GO" \
  $'h.held = firstNonEmpty(r.Scheduled, h.held)' $'h.held = r.Scheduled' \
  "$DUE" "${D}a_scheduled_night_that_held_stays_offered_after_a_green_one_by_hand"
assert_go_red "a canary run offered" "$DUE_GO" \
  $'\t\t\tif sub == dueCore {' $'\t\t\tif sub != "" {' \
  "$DUE" "${D}a_scheduled_canary_run_is_not_offered"

# ── what a night verifies ────────────────────────────────────────────────────
OUTCOME='^TestNightlyOutcome$'
O="--- FAIL: TestNightlyOutcome/"

assert_go_red "a red night verifies the version" "$OUTCOME_GO" \
  $'\tif o.Verdict == verdictRed {' $'\tif false {' \
  "$OUTCOME" "${O}a_red_cell_does_not"
assert_go_red "an unconcluded night verifies the version" "$OUTCOME_GO" \
  $'\tif !o.Concluded {' $'\tif false {' \
  "$OUTCOME" "${O}a_NOT_RUN_cell_does_not" "${O}a_halted_night_does_not"
assert_go_red "canary cells verify the version" "$OUTCOME_GO" \
  $'len(core) == 0 || len(missing) > 0' $'len(core) == 0' \
  "$OUTCOME" "${O}canary_cells_do_not_cover_the_core"
assert_go_red "a damaged login is no red night" "$OUTCOME_GO" \
  $'\treturn fmt.Sprintf("%s\'s login: %s", ag.Agent, ag.Login)' $'\treturn ""' \
  "$OUTCOME" "${O}a_login_that_was_damaged_spoils_the_night"
assert_go_red "one agent's login held against another" "$OUTCOME_GO" \
  $'\treturn loginReason(ag)\n' $'\tif r := loginReasons(m); len(r) > 0 {\n\t\treturn r[0]\n\t}\n\treturn ""\n' \
  '^(TestNightlyOutcome|TestNightlyDue)$' "${O}another_agent's_damaged_login_does_not" "${D}another_agent's_damaged_login_leaves_the_night_green_for_this_one"
assert_go_red "the public text not redacted" "$OUTCOME_GO" \
  $'code(redactPaths(text(c)))' $'code(text(c))' \
  '^TestNightlyOutcomeBody$' "--- FAIL: TestNightlyOutcomeBody"
assert_go_red "a path outside the home folder in the public text" "$OUTCOME_GO" \
  $'return hostPathRe.ReplaceAllString(s, "<path>")' $'return s' \
  '^(TestNightlyOutcomeBody|TestRedactPaths)$' "--- FAIL: TestNightlyOutcomeBody" "--- FAIL: TestRedactPaths"

BODY='^TestNightlyOutcomeBodyCountsKnownFailingCells$'
B="--- FAIL: TestNightlyOutcomeBodyCountsKnownFailingCells/"
assert_go_red "a known failing cell counted among those that held" "$OUTCOME_GO" \
  $'\t\t\tknown++' $'\t\t\tknown += 0' \
  "$BODY" "${B}one" "${B}all_but_one" "want a text that opens with"
assert_go_red "a known failing cell not named in the public text" "$OUTCOME_GO" \
  $'return c.KnownFailing != "" })' $'return false })' \
  "$BODY" "${B}one" "${B}all_but_one" 'the text lacks "\n**Known failing, no evidence for this version**\n\n- `basic-turn`: `0/5 phases passed`'
assert_go_red "a night of known failing cells verifies the version" "$OUTCOME_GO" \
  $'\tif !held {' $'\tif false {' \
  "$OUTCOME" "${O}only_known_failing_cells_do_not"
assert_go_red "a cell outside the core counted as one that held" "$OUTCOME_GO" \
  $'(c.KnownFailing == "" && slices.Contains(core, c.Cell))' $'c.KnownFailing == ""' \
  "$OUTCOME" "${O}a_cell_outside_the_core_that_held_changes_nothing_about_that"
assert_go_red "a cell that may be known failing verifies the version" "$OUTCOME_GO" \
  $'\t\tif c.CheckUnread != "" {' $'\t\tif false {' \
  "$OUTCOME" "${O}a_cell_that_may_be_known_failing_does_not"
assert_go_red "only a core cell's lost check result counts" "$OUTCOME_GO" \
  $'\t\tif c.CheckUnread != "" {' $'\t\tif c.CheckUnread != "" && slices.Contains(core, c.Cell) {' \
  "$OUTCOME" "${O}neither_does_such_a_cell_outside_the_core,_which_the_text_would_count_as_held"

# ── the agents' homes ────────────────────────────────────────────────────────
assert_sh_red "the login copied, not linked" "$HOME_SH" \
  'ln -s "$login"' 'cp "$login"' \
  "$NIGHTLY_TEST homes" "FAIL: its login is a link to the user's"
assert_sh_red "a replaced login link not noticed" "$HOME_SH" \
  $'  if [[ ! -L "$link" ]]; then\n    echo' $'  if [[ ! -L "$link" ]]; then\n    true' \
  "$NIGHTLY_TEST homes" "FAIL: a replaced login link is a red night — expected [1] got [0]"
assert_sh_red "a login that no longer parses not noticed" "$HOME_SH" \
  $'  elif ! jq -e \'type == "object" and length > 0\' "$login" >/dev/null 2>&1; then' $'  elif false; then' \
  "$NIGHTLY_TEST homes" "FAIL: a login that no longer parses is a red night — expected [1] got [0]"
# Harmless on purpose, should this file ever meet a real login: a newline.
assert_sh_red "removing the home reaches through the link" "$HOME_SH" \
  $'  rm -rf "${2:?}"' $'  echo >> "$2/${login##*/}"; rm -rf "${2:?}"' \
  "$NIGHTLY_TEST homes" "FAIL: what their links point to is untouched"
assert_sh_red "a home that holds the only token removed" "$HOME_SH" \
  $'&& ! -L "$2/${login##*/}" ]]; then' $'&& ! -L "$2/${login##*/}" ]] && false; then' \
  "$NIGHTLY_TEST homes" "FAIL: the token that only the home holds is kept"
assert_sh_red "a home removed under a running codex server" "$HOME_SH" \
  $' || [[ -n "$pids" ]]; }; then' $'; }; then' \
  "$NIGHTLY_TEST homes" "FAIL: the login link is still there for it"
assert_sh_red "the caller's home ignored" "$HOME_SH" \
  $'  [[ -n "$var" && -z "${!var:-}" ]] || return 1' $'  [[ -n "$var" ]] || return 1' \
  "$NIGHTLY_TEST homes" "FAIL: the caller's CODEX_HOME reaches the run"
assert_sh_red "a pi login for another provider used" "$HOME_SH" \
  $'  if [[ "$1" == pi && -e "$login" ]]' $'  if false && [[ "$1" == pi && -e "$login" ]]' \
  "$NIGHTLY_TEST homes" "FAIL: a pi login for another provider is NOT RUN"
assert_sh_red "the homes left behind" "$NIGHTLY_SH" \
  $'    [[ ! -d "$home" ]] || night_home_remove "${home##*/}" "$home"' $'    true' \
  "$NIGHTLY_TEST homes" "FAIL: the agents' homes — expected [gone]"
assert_sh_red "the halt not recorded in night.json" "$NIGHTLY_SH" \
  $'      halted: $halted, agents' $'      halted: "", agents' \
  "$NIGHTLY_TEST latest" "FAIL: night.json carries the halt"
assert_sh_red "a home path in a format diff" "$NIGHTLY_SH" \
  $'    1) first_line "$(jq -r' $'    1) printf "%s\\n" "$(jq -r' \
  "$NIGHTLY_TEST latest" "FAIL: a home path in a key is replaced"

# ── the scheduled night ──────────────────────────────────────────────────────
assert_sh_red "a blocked agent not told by its reason" "$SCHED_SH" \
  $'select(.decision == "blocked")' $'select(false)' \
  "$SCHED_TEST due" "FAIL: a failed lookup is told, by name — expected [*codex: the latest version could not be looked up*]"
assert_sh_red "something driven though nothing is due" "$SCHED_SH" \
  $'  [[ -n "$agents" ]] || return 0' $'  agents="${agents:-codex}"' \
  "$SCHED_TEST due" "FAIL: nothing due drives nothing"
assert_sh_red "a run that was not concluded not told" "$SCHED_SH" \
  $'select(.concluded | not)' $'select(false)' \
  "$SCHED_TEST red" "FAIL: a night with a cell that could not run is exit 2 — expected [2] got [0]"
assert_sh_red "a night that could not be judged not told" "$SCHED_SH" \
  $'    problem "$agents: the $kind night could not be judged"' $'    true' \
  "$SCHED_TEST red" "FAIL: a night whose report fails is told, with the reason" "FAIL: a night whose outcome fails is told, with the reason" \
  "FAIL: a night whose outcome says nothing is told, with the reason"
assert_sh_red "a report that failed used" "$SCHED_SH" \
  $'  if [[ $rc -gt 1 ]] || ! outcome=' $'  if ! outcome=' \
  "$SCHED_TEST red" "FAIL: a night whose report fails is exit 2, never idle or green"
assert_sh_red "an outcome that failed used" "$SCHED_SH" \
  $' --repo-root "$REPO_ROOT")" || [[ -z "$outcome" ]]' $' --repo-root "$REPO_ROOT" || true)" || [[ -z "$outcome" ]]' \
  "$SCHED_TEST red" "FAIL: a night whose outcome fails is exit 2, never idle or green — expected [2 could_not_run] got [0 green]"
assert_sh_red "an empty outcome used" "$SCHED_SH" \
  $' || [[ -z "$outcome" ]]; then' $'; then' \
  "$SCHED_TEST red" "FAIL: a night whose outcome says nothing is exit 2, never idle or green"
assert_sh_red "idle without a positive answer" "$SCHED_SH" \
  $'  if [[ "$DRY_RUN" == 0 && "$(ask_state \'.problems == []\')" == true ]]; then' $'  if false; then' \
  "$SCHED_TEST red" "FAIL: a night whose outcome names no agent is exit 2, never idle or green — expected [2 could_not_run] got [0 idle]"
assert_sh_red "one agent's verdict taken for another's" "$SCHED_SH" \
  $'any($r[]; .agent == $d.agent and ' $'any($r[]; ' \
  "$SCHED_TEST red" "FAIL: one agent without a verdict beside a green one is exit 2 — expected [2 could_not_run] got [0 green]"
assert_sh_red "a judge that cannot be built not told" "$SCHED_SH" \
  $'    problem "\\`of\\` could not be built' $'    echo "\\`of\\` could not be built' \
  "$SCHED_TEST due" "FAIL: and is told, with the reason — expected [*\`of\` could not be built*]"
assert_sh_red "a failed census silent" "$SCHED_SH" \
  $' --dry-run || problem "$agents: the census' $' --dry-run || echo "$agents: the census' \
  "$SCHED_TEST due" "FAIL: a dry run whose census fails is exit 2 — expected [2] got [0]"
assert_sh_red "the canary driven after a halt" "$SCHED_SH" \
  $'|| STOP="the $kind night halted all live driving"' $'|| true' \
  "$SCHED_TEST red" "FAIL: after a halted core night no canary cell is driven"
assert_sh_red "the canary driven after an abort" "$SCHED_SH" \
  $'    STOP="the $kind night did not finish"' $'    true' \
  "$SCHED_TEST red" "FAIL: an aborted night is exit 2, and nothing follows it — expected [2 1] got [2 2]"
assert_sh_red "a red night not told" "$SCHED_SH" \
  $'(.reasons + .problems | length) > 0 or' $'(.problems | length) > 0 or' \
  "$SCHED_TEST red" "FAIL: a red night tells once — expected [1] got [0]"
assert_sh_red "red does not win" "$SCHED_SH" \
  $'  if [[ "$outcome" == red ]]; then rc=1; elif' $'  if [[ "$outcome" == red && $rc == 0 ]]; then rc=1; elif' \
  "$SCHED_TEST red" "FAIL: red wins over a blocked agent — expected [1] got [2]"
assert_sh_red "no annotation of a red cell" "$SCHED_SH" \
  $'any(.results[]; .verdict == "red")' $'false' \
  "$SCHED_TEST red" "FAIL: a red cell starts the annotator with the night's directory"
assert_sh_red "the annotator started before the record is complete" "$SCHED_SH" \
  $'    annotation=started #' $'    annotation=early; (cd "$NIGHT" && "$IRRLICHT_NIGHTLY_ANNOTATE" "$NIGHT") #' \
  "$SCHED_TEST red" "FAIL: which finds a complete record"
assert_sh_red "a held version that is not recorded not told" "$SCHED_SH" \
  $'and (.record | not) and .version' $'and false and .version' \
  "$SCHED_TEST red" "FAIL: the text says that the version is not recorded, and why"
assert_sh_red "a version that is not verified offered for a pull request" "$SCHED_SH" \
  $'select(.night == "core" and .record)' $'select(.night == "core")' \
  "$SCHED_TEST red" "FAIL: the other agent of the night gets its pull request — expected [pi opened] got [codex failed | pi opened]"
assert_sh_red "the pull request no draft" "$SCHED_SH" \
  $'gh pr create --draft ' $'gh pr create ' \
  "$SCHED_TEST pr" "FAIL: as a draft against main"
assert_sh_red "an existing branch used" "$SCHED_SH" \
  $'  [[ $rc -ne 0 ]] || { PR_WHY="$branch is on origin' $'  [[ $rc -eq 0 ]] && rc=1; false && { PR_WHY="$branch is on origin' \
  "$SCHED_TEST pr" "FAIL: a branch without a pull request is not touched, and is exit 2 — expected [2 0 0 failed] got [0 1 1 opened]"
assert_sh_red "an earlier pull request ignored" "$SCHED_SH" \
  $'  [[ $rc -ne 0 ]] || { PR_RESULT=exists; PR_WHY="$branch had' $'  [[ $rc -eq 0 ]] && rc=1; false && { PR_RESULT=exists; PR_WHY="$branch had' \
  "$SCHED_TEST pr" "FAIL: an earlier pull request opens none, exit 0 — expected [0 0 exists] got [2 0 failed]"
assert_sh_red "a commit that is not on main used" "$SCHED_SH" \
  $'! git -C "$REPO_ROOT" merge-base --is-ancestor HEAD origin/main' $'false' \
  "$SCHED_TEST pr" "FAIL: nor is a commit that is not on main — expected [2 0] got [0 1]"
assert_sh_red "a checkout with an uncommitted change used" "$SCHED_SH" \
  $'[[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]' $'false' \
  "$SCHED_TEST pr" "FAIL: nor is a checkout with a change nobody committed — expected [2 0 failed] got [0 1 opened]" \
  "FAIL: the change is still there, and nothing was pushed"
assert_sh_red "a checkout left on the branch silent" "$SCHED_SH" \
  $'    problem "the checkout could not go back from $branch"' $'    true' \
  "$SCHED_TEST pr" "FAIL: a checkout that cannot go back to the night's ref is exit 2 — expected [2 opened] got [0 opened]"
assert_sh_red "a failed pull request silent" "$SCHED_SH" \
  $'  [[ "$PR_RESULT" != failed ]] || problem' $'  [[ "$PR_RESULT" != failed ]] || echo' \
  "$SCHED_TEST pr" "FAIL: a push that failed is exit 2 and opens none — expected [2 0] got [0 0]"
assert_sh_red "the gates inherit the notifier" "$SCHED_SH" \
  $'env -u IRRLICHT_NIGHTLY_NOTIFY ' $'env ' \
  "$SCHED_TEST pr" "FAIL: the push saw no notifier" "FAIL: the mutation suites the commit selects ran once, unbounded and without a notifier or an annotator"
assert_sh_red "a push without the mutation suites" "$SCHED_SH" \
  $'  gates tools/preflight.sh --changed --chunk 1/1; rc=$?' $'  rc=0' \
  "$SCHED_TEST pr" "FAIL: a night whose cells all held is exit 0 — expected [0 yellow] got [2 could_not_run]" "FAIL: it opens one pull request — expected [1] got [0]"
assert_sh_red "a mutation suite that did not pass ignored" "$SCHED_SH" \
  $'  [[ $rc -eq 0 ]] || { PR_WHY="the mutation suites' $'  true || { PR_WHY="the mutation suites' \
  "$SCHED_TEST pr" "FAIL: a mutation suite that did not pass is exit 2, and nothing is pushed — expected [2 0 0] got [2 1 0]"
assert_sh_red "what held not told" "$SCHED_SH" \
  $'| if . == [] then [] else ["Held every spec' $'| if true then [] else ["Held every spec' \
  "$SCHED_TEST pr" "FAIL: beside what held"
assert_sh_red "a red agent told as held" "$SCHED_SH" \
  $'[.results[] | select(.concluded and .verdict != "red") |' $'[.results[] | select(.concluded) |' \
  "$SCHED_TEST red" "FAIL: a red agent beside a green one is not told as held — expected [1 Held every spec: pi 1.11.0 (core cells).] got [1 Held every spec: codex 0.181.0"
assert_sh_red "an agent whose run was not concluded told as held" "$SCHED_SH" \
  $'[.results[] | select(.concluded and .verdict != "red") |' $'[.results[] | select(.verdict != "red") |' \
  "$SCHED_TEST red" "FAIL: nor is one whose run was not concluded — expected [2 Held every spec: pi 1.11.0 (core cells).] got [2 Held every spec: codex 0.181.0"
assert_sh_red "a missing pull request not tried again" "$SCHED_SH" \
  $'select((.held // "") != "")' $'select(false)' \
  "$SCHED_TEST retry" "FAIL: the next night opens it — expected [0 1 opened" "FAIL: a night that was killed between its cells and its pull request is made up for"
assert_sh_red "a failed try taken for a pull request" "$SCHED_SH" \
  $' and (.result == "opened" or .result == "exists"))' $')' \
  "$SCHED_TEST retry" "FAIL: the next night opens it — expected [0 1 opened"
assert_sh_red "a pull request of an older version taken for this one" "$SCHED_SH" \
  $'.agent == $a and .version == $v and (.result' $'.agent == $a and (.result' \
  "$SCHED_TEST retry" "FAIL: an older version has its pull request: the next night opens it — expected [0 codex 0.182.0 opened 2] got [0  1]"
assert_sh_red "another agent's pull request taken for this one" "$SCHED_SH" \
  $'.agent == $a and .version == $v and (.result' $'.version == $v and (.result' \
  "$SCHED_TEST retry" "FAIL: another agent has one for the same version: the next night opens it — expected [0 pi 0.181.0 opened 2] got [0  1]"
assert_sh_red "a known pull request asked for every night" "$SCHED_SH" \
  $' && ! pr_settled "$agent" "$version" || continue' $' || continue' \
  "$SCHED_TEST retry" "FAIL: the night after that is idle, though nobody merged it" "FAIL: and does not ask GitHub" "FAIL: once — expected [idle]"
assert_sh_red "a pull request opened though the canary turned red tonight" "$SCHED_SH" \
  $'  if jq -e --arg a "$agent" \'any(.results[]; .agent' $'  if false && jq -e --arg a "$agent" \'any(.results[]; .agent' \
  "$SCHED_TEST retry" "FAIL: none is opened in a night whose canary turned red — expected [codex canary|1 red 0 0] got [codex canary|1 red 1 1]"
assert_sh_red "a retry read as idle" "$SCHED_SH" \
  $'.results == [] and .prs == [] then "idle"' $'.results == [] then "idle"' \
  "$SCHED_TEST retry" "FAIL: and is not idle — expected [green] got [idle]"
assert_sh_red "a retry from tonight's directory" "$SCHED_SH" \
  $'"$NIGHTS_DIR/$3/core"' $'"$NIGHT/core"' \
  "$SCHED_TEST retry" "FAIL: the next night opens it — expected [0 1 opened"
assert_sh_red "the night of a retry not told" "$SCHED_SH" \
  $'[.prs[] | select(.night != $n)' $'[.prs[] | select(false)' \
  "$SCHED_TEST retry" "FAIL: with the night whose cells held"
assert_sh_red "a failing notifier ignored" "$SCHED_SH" \
  $'      problem "the notifier failed"' $'      true' \
  "$SCHED_TEST notify" "FAIL: a notifier that fails makes a green night exit 2"
assert_sh_red "a missing notifier silent" "$SCHED_SH" \
  $'printf \'nightly-scheduled: IRRLICHT_NIGHTLY_NOTIFY is not set, so nothing was sent.' $'true \'nightly-scheduled: IRRLICHT_NIGHTLY_NOTIFY is not set, so nothing was sent.' \
  "$SCHED_TEST notify" "FAIL: without a notifier the output says that nothing was sent"
assert_sh_red "the text not cut" "$SCHED_SH" \
  $'  SENT_TEXT="${SENT_TEXT:0:900}"\n' '' \
  "$SCHED_TEST notify" "FAIL: the notifier gets one argument of at most 900 characters"
assert_sh_red "the home folder in the text" "$SCHED_SH" \
  $'SENT_TEXT="${SENT_TEXT//"$HOME"/$tilde}"' $'true' \
  "$SCHED_TEST notify" "FAIL: with no home path in it"

# ── the dead-man check ───────────────────────────────────────────────────────
assert_sh_red "no night read as fine" "$SCHED_SH" \
  $'  [[ -n "$newest" ]] || { echo "no scheduled night is on record"; return 0; }' $'  [[ -n "$newest" ]] || return 0' \
  "$SCHED_TEST check" "FAIL: an empty directory: exit" "FAIL: no directory: exit" "FAIL: run by content it answers the same"
assert_sh_red "a night without a record read as fine" "$SCHED_SH" \
  $'  [[ -f "$record" ]] || {' $'  [[ -f "$record" ]] || return 0; false && {' \
  "$SCHED_TEST check" "FAIL: a night without a record: exit"
assert_sh_red "a night that never ended read as fine" "$SCHED_SH" \
  $'  [[ -n "$ended" ]] || {' $'  [[ -n "$ended" ]] || return 0; false && {' \
  "$SCHED_TEST check" "FAIL: a newer night that never ended: exit"
assert_sh_red "a record that does not parse read as fine" "$SCHED_SH" \
  $'    { echo "the record of the newest night, $newest, does not parse"; return 0; }' $'    return 0' \
  "$SCHED_TEST check" "FAIL: a record that does not parse: exit" "FAIL: a record without an end time: exit"
assert_sh_red "an unreadable end time read as fine" "$SCHED_SH" \
  $'  [[ "$age" =~ ^-?[0-9]+$ ]] || {' $'  [[ "$age" =~ ^-?[0-9]+$ ]] || return 0; false && {' \
  "$SCHED_TEST check" "FAIL: an end time that is none: exit"
assert_sh_red "a stale night read as fine" "$SCHED_SH" \
  $'(( age <= MAX_AGE * 3600 ))' $'true' \
  "$SCHED_TEST check" "FAIL: a stale night: exit" "FAIL: a narrower window: exit"
assert_sh_red "an end in the future read as fine" "$SCHED_SH" \
  $'  (( age >= 0 )) || {' $'  true || {' \
  "$SCHED_TEST check" "FAIL: an end in the future: exit"

# ── the entry script ─────────────────────────────────────────────────────────
assert_sh_red "the caller's variables passed on" "$RUN_SH" \
  $'env -i HOME=' $'env HOME=' \
  "$RUN_TEST" "FAIL: with the notifier, whose path may hold a space, and no variable nobody named"
assert_sh_red "a failed fetch ignored" "$RUN_SH" \
  $' || refuse "git fetch origin main failed' $' || echo "git fetch origin main failed' \
  "$RUN_TEST" "FAIL: no fetch, no night: exit 2, not a run on a stale main"
assert_sh_red "the worktree left behind" "$RUN_SH" \
  $'trap cleanup EXIT' $'true' \
  "$RUN_TEST" "FAIL: the worktree is gone, though a tracked file was dirty"
assert_sh_red "the exit status lost" "$RUN_SH" \
  $'exit "$rc"' $'exit 0' \
  "$RUN_TEST" "FAIL: exit 1 is passed on, and the worktree is gone" "FAIL: exit 2 is passed on, and the worktree is gone"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
