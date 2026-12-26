#!/usr/bin/env bash
# nightly-scheduled.sh — the unattended night of agent re-verification (#2231,
# phase N3): run what is due, tell somebody when it matters, and leave a record
# that a second schedule can check.
#
# Usage:
#   nightly-scheduled.sh --agents a,b [--dry-run]
#   nightly-scheduled.sh --check [--max-age-hours 26]
#
#   --agents   required, no default. An agent that happens to be ready on a host
#              must not spend anybody's quota because nobody listed it.
#   --dry-run  print what is due and nightly.sh's census for it. Writes no
#              record, drives nothing, sends nothing.
#   --check    the dead-man check: is there a scheduled night that ended within
#              the window? It needs only this file and jq.
#
# tools/nightly-agents-run.sh is the entry point for a scheduler: it runs this in
# a worktree of origin/main. This script decides with fixed rules and calls no
# LLM. The verdicts and the due table are the judge's (`of nightly due|report|
# outcome`, unit-tested); the runs are nightly.sh's.
#
# ONE NIGHT is one directory, <nights dir>/<UTC timestamp>-scheduled. It holds
# scheduled.json, written first without an end time and completed last, and the
# night dirs core/ and canary/ of the runs that were due.
#
# WHAT HAPPENS
#   1. `of nightly due` answers per agent: core, canary, skip or blocked. Blocked
#      means the latest version could not be looked up. Only when every agent is
#      a positive skip, and no pull request is missing (3), is the night idle: a
#      run that was due and left no verdict is a problem, never idle or green.
#   2. nightly.sh runs at most twice: the core cells of the agents due one, then
#      the canary cells. After a halt or an abort the second does not start: the
#      host may be unsafe (nightly.sh, HALT).
#   3. For each agent whose core night verifies a version (`of nightly outcome`)
#      that is not the verified one: a DRAFT pull request that records it, from a branch
#      nightly/verified-<agent>-<version>. A draft, because tools/
#      pr-merge-candidates.sh merges ready ones by itself and this needs a
#      person. Nothing here merges, or marks one ready. When a pull request for
#      it exists, in any state, nothing is done.
#      One that an earlier scheduled night could not open is tried again, from
#      that night's directory and without driving a cell, for as long as the
#      version is the latest and not the verified one and its last run is not red.
#   4. When the night is red, could not look or run, or opened a pull request:
#      IRRLICHT_NIGHTLY_NOTIFY, called once with one text of at most 900
#      characters. It names agents, cells, versions and the judge's reasons; no
#      agent output, and the home folder is replaced.
#   5. When a cell is red: IRRLICHT_NIGHTLY_ANNOTATE, called with the directory
#      once the record is complete.
# Both variables name one program (an absolute path, or a name on PATH), not a
# command line. Unset, nothing is called and the output says so. The annotator
# runs in the background and nothing reads its result.
#
# Exit codes:
#   0  idle, green or yellow
#   1  red. It wins over 2: a finding is not hidden by a second problem.
#      With --check: no scheduled night ended within the window.
#   2  could not look or could not run: a blocked agent, a run that did not start
#      or was not concluded, a pull request that could not be opened, a notifier
#      that failed, wrong usage
#
# Test seams: NIGHTLY_REPO_ROOT, NIGHTLY_OF (as in nightly.sh), NIGHTLY_SCRIPT
# (nightly.sh itself).
#
# Bash 3.2 compatible.

set -uo pipefail

refuse() { echo "nightly-scheduled: $*" >&2; exit 2; }

AGENTS=""
DRY_RUN=0
CHECK=0
MAX_AGE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --agents)        [[ $# -ge 2 ]] || refuse "--agents needs a value"; AGENTS="$2"; shift 2 ;;
    --dry-run)       DRY_RUN=1; shift ;;
    --check)         CHECK=1; shift ;;
    --max-age-hours) [[ $# -ge 2 ]] || refuse "--max-age-hours needs a value"; MAX_AGE="$2"; shift 2 ;;
    -h|--help)       sed -n '2,/^set -uo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
    *)               refuse "unknown argument: $1" ;;
  esac
done
if [[ "$CHECK" == 1 ]]; then
  [[ -z "$AGENTS" && "$DRY_RUN" == 0 ]] || refuse "--check takes only --max-age-hours"
  [[ "${MAX_AGE:=26}" =~ ^[1-9][0-9]{0,4}$ ]] || refuse "--max-age-hours '$MAX_AGE' is not a number of hours"
else
  [[ -z "$MAX_AGE" ]] || refuse "--max-age-hours belongs to --check"
  [[ -n "${AGENTS//[, ]/}" ]] || refuse "--agents is required: name the agents that may spend quota here"
fi

NIGHTS_DIR="${IRRLICHT_ONBOARD_NIGHTS_DIR:-$HOME/.local/state/irrlicht-onboard/nights}"
case "$NIGHTS_DIR" in /*) ;; *) NIGHTS_DIR="$PWD/$NIGHTS_DIR" ;; esac
HOST="$(hostname -s 2>/dev/null || hostname)"

# --- telling somebody ----------------------------------------------------------
# notify <text>: hands the text to the notifier. Sets SENT to sent, failed or
# not_configured, and SENT_TEXT to what was or would have been sent. 1 when the
# notifier failed.
notify() {
  local tilde='~'
  SENT_TEXT="$1"
  case "${HOME:-}" in "" | /) ;; *) SENT_TEXT="${SENT_TEXT//"$HOME"/$tilde}" ;; esac
  SENT_TEXT="${SENT_TEXT:0:900}"
  if [[ -z "${IRRLICHT_NIGHTLY_NOTIFY:-}" ]]; then
    SENT=not_configured
    printf 'nightly-scheduled: IRRLICHT_NIGHTLY_NOTIFY is not set, so nothing was sent. The text:\n%s\n' "$SENT_TEXT"
    return 0
  fi
  if "$IRRLICHT_NIGHTLY_NOTIFY" "$SENT_TEXT" </dev/null; then
    SENT=sent
    printf 'nightly-scheduled: sent:\n%s\n' "$SENT_TEXT"
    return 0
  fi
  SENT=failed
  printf 'nightly-scheduled: the notifier FAILED. The text:\n%s\n' "$SENT_TEXT" >&2
  return 1
}

# --- the dead-man check --------------------------------------------------------
# last_night_problem: prints why the newest scheduled night is no proof that the
# schedule works, or nothing. Whatever it cannot read is a problem, never fine.
last_night_problem() {
  local d newest="" record ended age
  for d in "$NIGHTS_DIR"/*-scheduled; do [[ -d "$d" ]] && newest="$d"; done # the names sort by time
  [[ -n "$newest" ]] || { echo "no scheduled night is on record"; return 0; }
  record="$newest/scheduled.json"; newest="${newest##*/}"
  [[ -f "$record" ]] || { echo "the newest night, $newest, left no record"; return 0; }
  ended="$(jq -r 'if (.ended_at | type) == "string" then .ended_at else error("no ended_at") end' "$record" 2>/dev/null)" ||
    { echo "the record of the newest night, $newest, does not parse"; return 0; }
  [[ -n "$ended" ]] || { echo "the newest night, $newest, started and never ended"; return 0; }
  age="$(jq -rn --arg t "$ended" 'now - ($t | fromdateiso8601) | floor' 2>/dev/null)"
  [[ "$age" =~ ^-?[0-9]+$ ]] || { echo "the end time of the newest night, $newest, does not parse"; return 0; }
  (( age >= 0 )) || { echo "the newest night, $newest, ended in the future ($ended)"; return 0; }
  (( age <= MAX_AGE * 3600 )) || echo "the newest night, $newest, ended $((age / 3600)) hours ago, at $ended"
}

if [[ "$CHECK" == 1 ]]; then
  if command -v jq >/dev/null 2>&1; then why="$(last_night_problem)"; else why="jq is not on PATH, so no record can be read"; fi
  if [[ -z "$why" ]]; then
    echo "nightly-scheduled: a scheduled night ended within the last $MAX_AGE hours"
    exit 0
  fi
  echo "nightly-scheduled: NO scheduled night ended within the last $MAX_AGE hours: $why" >&2
  notify "Agents nightly on $HOST: no night ended within the last $MAX_AGE hours: $why."
  exit 1
fi

# --- the night's record --------------------------------------------------------
for tool in git jq; do command -v "$tool" >/dev/null 2>&1 || refuse "$tool is required"; done
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="${NIGHTLY_REPO_ROOT:-$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel 2>/dev/null)}"
[[ -n "$REPO_ROOT" ]] && REF="$(git -C "$REPO_ROOT" rev-parse HEAD)" || refuse "not in a git checkout"
NIGHTLY="${NIGHTLY_SCRIPT:-$SCRIPT_DIR/nightly.sh}"

NAME="$(date -u +%Y%m%dT%H%M%SZ)-scheduled"
NIGHT="$NIGHTS_DIR/$NAME"
STATE="$(jq -nc --arg night "$NAME" --arg host "$HOST" --arg ref "$REF" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{schema: 1, night: $night, host: $host, ref: $ref, started_at: $at, ended_at: "", outcome: "", exit: null,
    due: [], results: [], reasons: [], problems: [], prs: [], annotation: "not_needed", notification: {result: "not_needed", text: ""}}')" ||
  refuse "jq could not build the record"

# set_state <jq filter> [jq options...]: edits STATE.
set_state() {
  local filter="$1" next
  shift
  next="$(jq -c "$@" "$filter" <<<"$STATE")" && [[ -n "$next" ]] || refuse "jq could not edit the record: $filter"
  STATE="$next"
}
ask_state() { jq -r "$1" <<<"$STATE"; }

write_state() {
  [[ "$DRY_RUN" == 0 ]] || return 0
  jq . <<<"$STATE" > "$NIGHT/scheduled.json.tmp" && mv "$NIGHT/scheduled.json.tmp" "$NIGHT/scheduled.json" || refuse "cannot write $NIGHT/scheduled.json"
}

# problem <text>: something could not be looked up or run. Never silent, never 0.
problem() {
  echo "nightly-scheduled: $1" >&2
  set_state '.problems += [$p]' --arg p "$1"
}

if [[ "$DRY_RUN" == 0 ]]; then
  [[ ! -e "$NIGHT" ]] || refuse "$NIGHT exists already"
  (umask 077 && mkdir -p "$NIGHT") || refuse "cannot create $NIGHT"
  write_state
fi

# finish: decides the outcome, tells somebody when it matters, completes the
# record and exits.
finish() {
  local rc=0 outcome line
  # Idle and green need a positive answer: every agent is a skip, or has the
  # verdict of the run it was due. Asked only when nothing else went wrong, for
  # then a problem has said already why a verdict is missing.
  if [[ "$DRY_RUN" == 0 && "$(ask_state '.problems == []')" == true ]]; then
    while IFS= read -r line; do [[ -z "$line" ]] || problem "$line"; done < <(ask_state '.results as $r
      | if .due == [] then "nothing says what was due" else .due[] end
      | if type == "string" then . else
          select(.decision != "skip") | . as $d | select(any($r[]; .agent == $d.agent and .night == $d.decision) | not)
          | "\(.agent): it was due a \(.decision) run, and nothing says how it ended" end')
  fi
  outcome="$(ask_state 'if (.reasons | length) > 0 then "red"
    elif (.problems | length) > 0 then "could_not_run"
    elif .results == [] and .prs == [] then "idle"
    elif any(.results[]; .verdict == "yellow") then "yellow" else "green" end')"
  if [[ "$DRY_RUN" == 0 && "$(ask_state '(.reasons + .problems | length) > 0 or any(.prs[]; .result == "opened")')" == true ]]; then
    notify "$(jq -r --arg outcome "$outcome" '
      ["Agents nightly on \(.host), \(.night): \($outcome | ascii_upcase | gsub("_"; " "))."]
      + [.prs[] | select(.result == "opened") | "New draft PR for \(.agent) \(.version): \(.url)"]
      + (.night as $n | [.results[] | select(.concluded and .verdict != "red") | "\(.agent) \(.version) (\(.night) cells)"]
          + [.prs[] | select(.night != $n) | "\(.agent) \(.version) (core cells of \(.night))"]
          | if . == [] then [] else ["No red cell: \(join(", "))."] end)
      + [.problems[] | "- " + .] + [.reasons[] | "- " + .] | join("\n")' <<<"$STATE")" ||
      problem "the notifier failed"
    set_state '.notification = {result: $r, text: $t}' --arg r "$SENT" --arg t "$SENT_TEXT"
  fi
  if [[ "$(ask_state '.problems | length')" != 0 ]]; then rc=2; fi
  if [[ "$outcome" == red ]]; then rc=1; elif [[ $rc == 2 ]]; then outcome=could_not_run; fi
  set_state '.outcome = $o | .exit = $rc | .ended_at = $at' --arg o "$outcome" --argjson rc "$rc" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  write_state
  if [[ "$DRY_RUN" == 1 ]]; then
    echo "nightly-scheduled: dry run: nothing was driven, written or sent${IRRLICHT_NIGHTLY_NOTIFY:+; a notifier is set}"
  else
    echo "nightly-scheduled: $outcome (exit $rc), recorded in $NIGHT"
  fi
  # Last, because the annotator reads the record. In the background, and outside
  # this checkout, which is removed after the night.
  if [[ "$(ask_state .annotation)" == started ]]; then
    (cd "$NIGHT" && nohup "$IRRLICHT_NIGHTLY_ANNOTATE" "$NIGHT" </dev/null >"$NIGHT/annotate.log" 2>&1 &)
  fi
  exit "$rc"
}

# --- 1. what is due --------------------------------------------------------------
OF="${NIGHTLY_OF:-}"
if [[ -z "$OF" ]]; then
  OF="$REPO_ROOT/.build/nightly/of"
  if ! { mkdir -p "${OF%/*}" && (cd "$REPO_ROOT" && go build -o "$OF" ./tools/onboarding-factory/cmd/of); }; then
    problem "\`of\` could not be built, so nobody can say what is due"
    finish
  fi
fi
export NIGHTLY_OF="$OF"

due="$("$OF" nightly due --json --agents "$AGENTS" --nights-dir "$NIGHTS_DIR" --repo-root "$REPO_ROOT")" &&
  jq -e 'type == "array" and length > 0 and all(.[]; .decision as $d | ["blocked", "core", "canary", "skip"] | index($d) != null)' <<<"$due" >/dev/null || {
  problem "\`of nightly due\` did not say what is due"
  finish
}
set_state '.due = $due' --argjson due "$due"
write_state
ask_state '.due[] | "nightly-scheduled: \(.agent): \(.decision): \(.reason)"'
while IFS= read -r line; do [[ -z "$line" ]] || problem "$line"; done < <(ask_state '.due[] | select(.decision == "blocked") | "\(.agent): \(.reason)"')

# pr_settled <agent> <version>: a scheduled night opened or found its pull
# request. A record that cannot be read settles nothing: GitHub is asked then.
pr_settled() {
  local f
  for f in "$NIGHTS_DIR"/*-scheduled/scheduled.json; do
    jq -e --arg a "$1" --arg v "$2" 'any(.prs[]; .agent == $a and .version == $v and (.result == "opened" or .result == "exists"))' "$f" >/dev/null 2>&1 && return 0
  done
  return 1
}
# Pull requests that are still missing: one line of agent, version and night each.
MISSING=""
while IFS=$'\t' read -r agent version from; do
  [[ -n "$agent" ]] && ! pr_settled "$agent" "$version" || continue
  echo "nightly-scheduled: $agent: the pull request for $version is still missing and is tried again, from $from"
  MISSING="$MISSING$agent"$'\t'"$version"$'\t'"$from"$'\n'
done < <(ask_state '.due[] | select((.held // "") != "") | [.agent, .latest, .held] | @tsv')

# --- 2. run it -------------------------------------------------------------------
STOP=""
# drive <core|canary>: one nightly.sh over the agents due that, and its verdicts.
drive() {
  local kind="$1" agents agent dir="$NIGHT/$1" rc outcome
  agents="$(jq -r --arg k "$kind" '[.due[] | select(.decision == $k) | .agent] | join(",")' <<<"$STATE")"
  [[ -n "$agents" ]] || return 0
  if [[ -n "$STOP" ]]; then problem "$agents: the $kind cells were not started: $STOP"; return 0; fi
  if [[ "$DRY_RUN" == 1 ]]; then
    bash "$NIGHTLY" --versions latest --shared-host --agents "$agents" --cells "$kind" --dry-run || problem "$agents: the census of the $kind cells failed"
    return 0
  fi
  bash "$NIGHTLY" --versions latest --shared-host --agents "$agents" --cells "$kind" --night-dir "$dir"; rc=$?
  if [[ $rc -ne 0 ]]; then
    problem "$agents: the $kind night refused to start or aborted (nightly.sh exit $rc)"
    STOP="the $kind night did not finish"
    return 0
  fi
  [[ "$(jq -r '.halted // ""' "$dir/night.json" 2>/dev/null)" == "" ]] || STOP="the $kind night halted all live driving"
  "$OF" nightly report "$dir"; rc=$?
  if [[ $rc -gt 1 ]] || ! outcome="$("$OF" nightly outcome "$dir" --repo-root "$REPO_ROOT")" || [[ -z "$outcome" ]]; then
    problem "$agents: the $kind night could not be judged"
    return 0
  fi
  set_state '.results += [$o[] | {agent, night: $k, version, verified, verdict, concluded, record, why_not}] | .reasons += $r[0].reasons' \
    --argjson o "$outcome" --arg k "$kind" --slurpfile r "$dir/report.json"
  # A red night always gives a reason; were there none, the exit code would say 0.
  [[ $rc -eq 0 ]] || set_state 'if .reasons == [] then .reasons = [$x] else . end' --arg x "the $kind night is red"
  while IFS= read -r agent; do [[ -z "$agent" ]] || problem "$agent: its $kind run was not concluded, so it stays due"; done \
    < <(jq -r '.[] | select(.concluded | not) | .agent' <<<"$outcome")
  write_state
}
drive core
drive canary
if [[ "$DRY_RUN" == 1 ]]; then finish; fi

# --- 3. a draft pull request per newly verified version ----------------------------
# open_pr <agent> <version> <night>: opens it from the core cells of that
# scheduled night. Sets PR_RESULT to opened, exists or failed, PR_URL, and PR_WHY
# for the last two. It commits in this checkout, on a branch of its own, and comes
# back to the night's ref.
open_pr() {
  local agent="$1" version="$2" branch="nightly/verified-$1-$2" rc out title body="$NIGHT/pr-$1.md"
  PR_RESULT=failed; PR_URL=""; PR_WHY=""
  # Both helpers print FAIL for "absent", which is the good answer here.
  out="$(cd "$REPO_ROOT" && bash tools/lib/pr-exists.sh "$branch" 2>&1 </dev/null)"; rc=$?
  [[ $rc -ne 0 ]] || { PR_RESULT=exists; PR_WHY="$branch had a pull request before"; return 0; }
  [[ $rc -eq 1 ]] || { PR_WHY="could not ask GitHub for a pull request of $branch"; echo "$out" >&2; return 0; }
  # What such a branch holds is not known, so nothing is opened from it.
  out="$(cd "$REPO_ROOT" && bash tools/lib/ref-exists.sh origin "$branch" 2>&1 </dev/null)"; rc=$?
  [[ $rc -ne 0 ]] || { PR_WHY="$branch is on origin without a pull request: open one by hand, or delete the branch"; return 0; }
  [[ $rc -eq 1 ]] || { PR_WHY="could not ask origin for $branch"; echo "$out" >&2; return 0; }
  # The pull request must hold one commit: the record. So: no branch of anybody's,
  # nothing that is not on main, nothing uncommitted.
  if git -C "$REPO_ROOT" symbolic-ref -q HEAD >/dev/null || ! git -C "$REPO_ROOT" merge-base --is-ancestor HEAD origin/main ||
    [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
    PR_WHY="this checkout is not a clean, detached commit of origin/main (tools/nightly-agents-run.sh makes one)"
    return 0
  fi
  "$OF" nightly outcome "$NIGHTS_DIR/$3/core" --repo-root "$REPO_ROOT" --body "$agent" > "$body" || { PR_WHY="the text could not be written"; return 0; }
  git -C "$REPO_ROOT" switch -q -c "$branch" || { PR_WHY="a local branch $branch exists and is not on origin: delete it"; return 0; }
  title="chore(replaydata): record $agent $version as verified"
  if push_record; then
    PR_URL="$(cd "$REPO_ROOT" && gh pr create --draft --base main --head "$branch" --title "$title" --body-file "$body" </dev/null)" && [[ "$PR_URL" == *https://*/pull/* ]] ||
      { PR_URL=""; PR_WHY="$branch is pushed, but no pull request could be opened for it"; }
    if [[ -n "$PR_URL" ]]; then PR_URL="https://${PR_URL##*https://}"; PR_RESULT=opened; fi
  fi
  git -C "$REPO_ROOT" switch -q --discard-changes --detach "$REF" && git -C "$REPO_ROOT" branch -q -D "$branch" ||
    problem "the checkout could not go back from $branch"
}

# gates <script> [args...]: runs one of this checkout's gate scripts. Their tests
# include this script's own, which must not find a real notifier.
gates() {
  (cd "$REPO_ROOT" && env -u IRRLICHT_NIGHTLY_NOTIFY -u IRRLICHT_NIGHTLY_ANNOTATE -u IRRLICHT_ONBOARD_NIGHTS_DIR -u NIGHTLY_OF bash "$@") </dev/null
}

# push_record: open_pr's edit, commit and push. 1 with PR_WHY.
push_record() {
  local rc
  "$OF" agent update --id "$agent" --verified-version "$version" --repo-root "$REPO_ROOT" || { PR_WHY="\`of agent update\` refused"; return 1; }
  git -C "$REPO_ROOT" commit -q -m "$title" -- replaydata/agents || { PR_WHY="git commit failed"; return 1; }
  # The commit always selects a mutation suite, because it changes scenarios.json
  # (tools/lib/mutation-subjects.tsv). The push only looks for its pass on record
  # and starts none, so the first real night could not push (2026-12-25).
  gates tools/preflight.sh --changed --chunk 1/1; rc=$?
  [[ $rc -eq 0 ]] || { PR_WHY="the mutation suites this commit selects did not pass (tools/preflight.sh --changed --chunk 1/1, exit $rc)"; return 1; }
  # No tool call limit here, so one long budget instead of repeated short ones.
  # 3 is "pushed without a status": CI then runs every job itself.
  gates tools/push-attested.sh --budget 7200; rc=$?
  [[ $rc -eq 0 || $rc -eq 3 ]] || { PR_WHY="tools/push-attested.sh did not push $branch (exit $rc)"; return 1; }
}

while IFS=$'\t' read -r agent version from <&3; do
  [[ -n "$agent" ]] || continue
  if jq -e --arg a "$agent" 'any(.results[]; .agent == $a and .verdict == "red")' <<<"$STATE" >/dev/null; then
    echo "nightly-scheduled: $agent: the pull request for $version waits: a cell is red on it tonight"
    continue
  fi
  open_pr "$agent" "$version" "$from"
  echo "nightly-scheduled: pull request for $agent $version: $PR_RESULT ${PR_URL:-($PR_WHY)}"
  set_state '.prs += [{agent: $a, version: $v, night: $n, result: $r, url: $u, why: $w}]' --arg n "$from" --arg a "$agent" --arg v "$version" --arg r "$PR_RESULT" --arg u "$PR_URL" --arg w "$PR_WHY"
  [[ "$PR_RESULT" != failed ]] || problem "no pull request for $agent $version: $PR_WHY"
done 3< <(ask_state '.night as $n | .results[] | select(.night == "core" and .record) | [.agent, .version, $n] | @tsv'; printf '%s' "$MISSING")
# No red cell, and still no pull request: nobody would look for that. It does not
# say that every spec held, because a known failing cell is not red either.
while IFS= read -r line; do [[ -z "$line" ]] || problem "$line"; done < <(ask_state '.results[]
  | select(.night == "core" and .concluded and .verdict != "red" and (.record | not) and .version != .verified)
  | "\(.agent): no cell was red on \(.version), and it is not recorded as verified: \(.why_not)"')

# --- 4. somebody to read a red cell --------------------------------------------------
if [[ "$(ask_state 'any(.results[]; .verdict == "red")')" == true ]]; then
  if [[ -z "${IRRLICHT_NIGHTLY_ANNOTATE:-}" ]]; then
    annotation=not_configured
  elif ! command -v -- "$IRRLICHT_NIGHTLY_ANNOTATE" >/dev/null; then
    annotation=not_found
  else
    annotation=started # by finish, when the record is complete
  fi
  echo "nightly-scheduled: annotation of the red cells: $annotation"
  set_state '.annotation = $a' --arg a "$annotation"
fi

finish
