#!/usr/bin/env bash
# nightly-scheduled_test.sh — drives scripts/nightly-scheduled.sh (#2231, phase
# N3) in scratch repositories.
#
# Real: the script, `of` built from this checkout (the due table, the report, the
# outcome, the pull request text, `of agent update`), tools/lib/ref-exists.sh and
# pr-exists.sh, and git against a scratch origin. Stubbed: nightly.sh
# (NIGHTLY_SCRIPT: it writes the night dir a row asks for; nightly_test.sh drives
# the real one, and the section `joined` here puts the two together), the
# registry answer, gh, push-attested.sh, the notifier and the annotator. HOME and
# the nights directory are scratch folders, so nothing here can reach a real
# night, a real login or a real notifier.
#
# Usage: nightly-scheduled_test.sh [due|red|pr|retry|notify|check|joined]...   default: all.
# One section is for the mutation suite. Bash 3.2 compatible.

set -uo pipefail

SECTIONS=" ${*:-due red pr retry notify check joined} "
DIR="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$DIR/../../../.." && pwd)"
SCHEDULED="$DIR/../nightly-scheduled.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/nightly-sched.XXXXXX")" || exit 1
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
# On one line: a report's "# " heading at the start of one reads as a build error
# to the mutation suite.
fail() { echo "  FAIL: $1 — expected [$2] got [${3//$'\n'/ | }]"; fails=$((fails + 1)); return 0; }
assert_eq() { [[ "$3" == "$2" ]] && pass "$1" || fail "$1" "$2" "$3"; return 0; }
assert_contains() { [[ "$3" == *"$2"* ]] && pass "$1" || fail "$1" "*$2*" "$3"; return 0; }
assert_lacks() { [[ "$3" != *"$2"* ]] && pass "$1" || fail "$1" "no *$2*" "$3"; return 0; }
section() { [[ "$SECTIONS" == *" $1 "* ]] && echo "== $1: $2 =="; }

for tool in jq go git; do command -v "$tool" >/dev/null 2>&1 || { echo "  FAIL: $tool not found" >&2; exit 1; }; done
REAL_OF="${NIGHTLY_TEST_REAL_OF:-$TMP/real-of}"
if [[ ! -x "$REAL_OF" ]] && ! (cd "$REPO" && go build -o "$REAL_OF" ./tools/onboarding-factory/cmd/of) 2>"$TMP/build.err"; then
  echo "  FAIL: could not build of: $(cat "$TMP/build.err")" >&2
  exit 1
fi
export REAL_OF HOME="$TMP/home"
unset IRRLICHT_NIGHTLY_NOTIFY IRRLICHT_NIGHTLY_ANNOTATE IRRLICHT_ONBOARD_NIGHTS_DIR NIGHTLY_OF NIGHTLY_SCRIPT GH_REPO
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t GIT_CONFIG_GLOBAL=/dev/null
STUBS="$TMP/stubs"; mkdir -p "$STUBS/bin" "$HOME"

# of: `nightly due` gets the latest versions from $CTL/latest.<agent>; an agent
# without one is looked up at an address where nothing answers. $CTL/report-rc is
# an exit status for `nightly report` instead of a report; $CTL/outcome is a jq
# filter over what the real `nightly outcome` prints.
cat > "$STUBS/of" <<'EOS'
#!/usr/bin/env bash
if [[ "$1 $2" == "nightly due" ]]; then
  [[ ! -f "$CTL/due-fails" ]] || exit 2
  shift 2
  for f in "$CTL"/latest.*; do set -- "$@" --latest "${f##*/latest.}=$(cat "$f")"; done
  export IRRLICHT_RELEASE_NPM_URL=http://127.0.0.1:9 IRRLICHT_RELEASE_RETRY_PAUSE=0
  exec "$REAL_OF" nightly due "$@"
fi
# What the real nightly.sh asks about the made-up bundles of the section `joined`.
case "$1 $2" in
  "release latest") cat "$CTL/latest.$3"; exit ;;
  "record check") echo '{"verdict":"green","axes":[{"axis":"state","verdict":"pass","summary":"3/3 phases passed"}]}'; exit 0 ;;
  "shape "*) exit 0 ;;
  "nightly report") [[ ! -f "$CTL/report-rc" ]] || exit "$(cat "$CTL/report-rc")" ;;
  "nightly outcome") if [[ -f "$CTL/outcome" && " $* " != *" --body "* ]]; then "$REAL_OF" "$@" | jq "$(cat "$CTL/outcome")"; exit; fi ;;
esac
exec "$REAL_OF" "$@"
EOS

# nightly.sh: refuses any call but the one the scheduled night may make, then
# writes a night. $CTL/cell.<agent>.<cell> holds green (default), yellow, red,
# flaky or not_run; $CTL/night.<kind> holds abort, halt, notready or nocensus;
# $CTL/login.<agent> what the end-of-night check of its login found.
cat > "$STUBS/nightly.sh" <<'EOS'
#!/usr/bin/env bash
echo "$*" >> "$CTL/nightly.calls"
[[ "$1 $2 $3 $4 $6" == "--versions latest --shared-host --agents --cells" ]] || { echo "nightly stub: unexpected call: $*" >&2; exit 64; }
agents="$5"; kind="$7"; dir="${9:-}"
beh="$(cat "$CTL/night.$kind" 2>/dev/null)"
if [[ "$8" == --dry-run ]]; then echo "census of $agents $kind"; [[ "$beh" != nocensus ]]; exit; fi
[[ "$beh" != abort ]] || exit 2
mkdir -p "$dir/logs"; : > "$dir/cells.jsonl"
now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; ref="$(git -C "$NIGHTLY_REPO_ROOT" rev-parse HEAD)"; halted=""
[[ "$beh" != halt ]] || halted="halted after codex/basic-turn: timeout"
entries="[]"
for a in $(tr ',' ' ' <<<"$agents"); do
  v="$(cat "$CTL/latest.$a")"; status=ready; cells="$("$NIGHTLY_OF" nightly select --agent "$a" --cells "$kind" --repo-root "$NIGHTLY_REPO_ROOT")"
  [[ "$beh" != notready ]] || { status=not_run; cells=""; }
  for c in $cells; do
    state="$(cat "$CTL/cell.$a.$c" 2>/dev/null || echo green)"; n=0
    case "$state" in green) set -- 0:0 ;; yellow) set -- 0:1 ;; red) set -- 1:0 1:0 ;; flaky) set -- 1:0 0:0 ;; not_run) set -- refused ;; esac
    for r in "$@"; do
      n=$((n + 1))
      if [[ "$r" == refused ]]; then
        jq -nc --arg a "$a" --arg c "$c" '{agent: $a, cell: $c, attempt: 1, run_rc: 1, stderr: "AGENT-OUTPUT"}'
      else
        jq -nc --arg a "$a" --arg c "$c" --argjson n "$n" --arg v "$v" --argjson check "${r%:*}" --argjson shape "${r#*:}" \
          '{agent: $a, cell: $c, attempt: $n, run_rc: 0, manifest_verdict: "STAGED", check_exit: $check, check_axes: (if $check == 1 then ["state"] else [] end),
            shape_exit: $shape, shape_reason: (if $shape == 1 then "+key_paths a.b" else "" end), version_requested: $v, version_start: $v, version_end: $v}'
        [[ "$r" != 0:* ]] || echo '{"verdict":"green","axes":[{"axis":"state","verdict":"pass","summary":"3/3 phases passed"}]}' > "$dir/logs/$a-$c-$n.check.json"
      fi
    done
  done >> "$dir/cells.jsonl"
  entries="$(jq -c --arg a "$a" --arg v "$v" --arg s "$status" --arg cells "$cells" --arg login "$(cat "$CTL/login.$a" 2>/dev/null)" --arg verified "$("$NIGHTLY_OF" nightly due --json --agents "$a" --repo-root "$NIGHTLY_REPO_ROOT" --nights-dir /nonexistent | jq -r '.[0].verified')" \
    '. + [{agent: $a, installed: $v, verified: $verified, latest: $v, tested: $v, status: $s, login: $login, cells: ($cells | split("\n") | map(select(. != "")))}]' <<<"$entries")"
done
jq -n --arg now "$now" --arg ref "$ref" --arg halted "$halted" --argjson agents "$entries" \
  '{schema: 3, versions: "latest", night: "n", host: "testhost", started_at: $now, ended_at: $now, ref: $ref, ref_end: $ref, replaydata_changed: false, halted: $halted, agents: $agents}' > "$dir/night.json"
: > "$dir/complete"
EOS

cat > "$STUBS/bin/gh" <<'EOS'
#!/usr/bin/env bash
echo "$*" >> "$CTL/gh.calls"
case "$1 $2" in
  "pr list") cat "$CTL/pr-list" 2>/dev/null || echo '[]' ;;
  "pr create")
    [[ ! -f "$CTL/pr-create-fails" ]] || { echo "gh: boom" >&2; exit 1; }
    while [[ $# -gt 0 ]]; do [[ "$1" != --body-file ]] || cp "$2" "$CTL/pr-body"; shift; done
    echo "https://github.com/o/r/pull/7" ;;
  *) echo "gh stub: unexpected: $*" >&2; exit 64 ;;
esac
EOS
for n in notify annotate; do
  cat > "$STUBS/$n" <<EOS
#!/usr/bin/env bash
[[ $n != annotate ]] || cp "\$1/scheduled.json" "\$CTL/annotate.saw"
echo "\$#" >> "\$CTL/$n.calls"; printf '%s' "\$1" > "\$CTL/$n.text"
[[ ! -f "\$CTL/$n-fails" ]]
EOS
done
chmod +x "$STUBS/of" "$STUBS/bin/gh" "$STUBS/notify" "$STUBS/annotate"

# The template repository: a catalog where codex and pi have three core cells
# observed, the two helpers the script calls, and stubs of the gates. The push
# stub refuses what the real pre-push hook refused on 2026-12-25: a commit whose
# mutation suites have no pass on record. It starts none itself, as the real one.
SEED="$TMP/seed"
mkdir -p "$SEED/replaydata/agents" "$SEED/tools/lib"
cp "$REPO/tools/lib/ref-exists.sh" "$REPO/tools/lib/pr-exists.sh" "$SEED/tools/lib/" || exit 1
cat > "$SEED/tools/push-attested.sh" <<'EOS'
#!/usr/bin/env bash
echo "$* notify=${IRRLICHT_NIGHTLY_NOTIFY-unset}" >> "$CTL/push.calls"
[[ "$(cat "$CTL/chunk.passed" 2>/dev/null)" == "$(git rev-parse HEAD)" ]] || { echo "tools/lib mutation suites NOT RUN. Run tools/preflight.sh --changed --chunk 1/1" >&2; exit 1; }
[[ ! -f "$CTL/push-rc" ]] || { rc="$(cat "$CTL/push-rc")"; [[ "$rc" == 3 ]] || exit "$rc"; }
if [[ -f "$CTL/push-kills" ]]; then # the night, as a scheduler's time limit would
  p=$PPID
  while [[ "$(ps -o command= -p "$p")" == *nightly-scheduled.sh* ]]; do night=$p; p="$(ps -o ppid= -p "$p" | tr -d ' ')"; done
  kill -9 "$night"; exit 1
fi
git push -q origin HEAD || exit 1
[[ ! -f "$CTL/push-locks" ]] || : > "$(git rev-parse --git-dir)/index.lock"
exit "${rc:-0}"
EOS
cat > "$SEED/tools/preflight.sh" <<'EOS'
#!/usr/bin/env bash
echo "$* notify=${IRRLICHT_NIGHTLY_NOTIFY-unset} annotate=${IRRLICHT_NIGHTLY_ANNOTATE-unset}" >> "$CTL/chunk.calls"
[[ "$*" == "--changed --chunk 1/1" ]] || exit 2
[[ ! -f "$CTL/chunk-rc" ]] || exit "$(cat "$CTL/chunk-rc")"
git rev-parse HEAD > "$CTL/chunk.passed"
EOS
jq -n '{meta: {min_versions: {codex: "0.1.0", pi: "0.1.0"}, verified_versions: {codex: "0.147.0", pi: "0.83.0"},
    release_sources: {codex: {kind: "npm", id: "@openai/codex"}, pi: {kind: "npm", id: "pi"}}},
  scenarios: [["1.1", "session-start"], ["2.1", "basic-turn"], ["2.2", "auto-executed-tool-call"] | {id: .[0], name: .[1], description: "d", process: "p", acceptance_criteria: "a"}]}' \
  > "$SEED/replaydata/agents/scenarios.json"
for a in codex pi; do
  for c in 1-1_session-start 2-1_basic-turn 2-2_auto-executed-tool-call; do
    d="$SEED/replaydata/agents/$a/scenarios/$c"; mkdir -p "$d/recordings/r1"
    jq -n --arg n "${c#*_}" '{scenario_id: $n, details: {assessment: {agent_supports: "yes", daemon_capability: "full", driver_capability: "ready"}}}' > "$d/metadata.json"
    echo '{"schema_version":1}' > "$d/expected.jsonl"
    jq -nc --arg a "$a" '{seq: 1, ts: "2026-05-01T00:00:00Z", kind: "transcript_new", session_id: "s", adapter: $a}' > "$d/recordings/r1/events.jsonl"
    for f in manifest.json transcript.jsonl transcript.jsonl.replay.json.golden; do echo '{}' > "$d/recordings/r1/$f"; done
  done
done
git -C "$SEED" init -q -b main && git -C "$SEED" add -A && git -C "$SEED" commit -q -m seed || { echo "  FAIL: cannot create the seed repository" >&2; exit 1; }

# new_case <name>: a detached checkout of a scratch origin, and empty controls.
# Both agents are on their verified version until a case says otherwise.
new_case() {
  CASE="$TMP/$1"; export CTL="$CASE/ctl"; NREPO="$CASE/repo"; NIGHTS="$CASE/nights"
  mkdir -p "$CTL" "$NIGHTS"
  git clone -q --bare "$SEED" "$CASE/origin.git" && git clone -q "$CASE/origin.git" "$NREPO" && git -C "$NREPO" switch -q --detach || { echo "  FAIL: cannot create the case repository" >&2; exit 1; }
  : > "$CTL/nightly.calls"
  echo 0.147.0 > "$CTL/latest.codex"; echo 0.83.0 > "$CTL/latest.pi"
}
new_release() { echo 0.181.0 > "$CTL/latest.codex"; }

# Nights are named by the second, and a second one in the same second is refused.
await_free_name() { while [[ -e "$NIGHTS/$(date -u +%Y%m%dT%H%M%SZ)-scheduled" ]]; do sleep 0.1; done; }

# sched <args...>: runs the script; sets RC, OUT, NIGHT and REC (the record).
# CASE_OF= makes it build its own `of`.
sched() {
  RC=0; await_free_name
  OUT="$(IRRLICHT_ONBOARD_NIGHTS_DIR="$NIGHTS" NIGHTLY_REPO_ROOT="$NREPO" NIGHTLY_OF="${CASE_OF-$STUBS/of}" NIGHTLY_SCRIPT="$STUBS/nightly.sh" \
    PATH="$STUBS/bin:$PATH" "$BASH" "$SCHEDULED" "$@" 2>&1)" || RC=$?
  NIGHT="$(find "$NIGHTS" -mindepth 1 -maxdepth 1 -name '*-scheduled' 2>/dev/null | sort | tail -n1)"
  REC="$NIGHT/scheduled.json"
}
told() { IRRLICHT_NIGHTLY_NOTIFY="$STUBS/notify" IRRLICHT_NIGHTLY_ANNOTATE="$STUBS/annotate" sched "$@"; }
rec() { jq -r "$1" "$REC" 2>&1; }
count() { local n; n="$(grep -c "" "$CTL/$1.calls" 2>/dev/null)"; echo "${n:-0}"; }
creates() { local n; n="$(grep -c '^pr create' "$CTL/gh.calls" 2>/dev/null)"; echo "${n:-0}"; }
# past_night <days ago> <dir name>: a finished green core night of both agents.
past_night() {
  local d="$NIGHTS/$2"
  NIGHTLY_REPO_ROOT="$NREPO" NIGHTLY_OF="$STUBS/of" bash "$STUBS/nightly.sh" --versions latest --shared-host --agents codex,pi --cells core --night-dir "$d" || exit 1
  jq --argjson days "$1" '.started_at = (now - $days * 86400 | floor | todateiso8601)' "$d/night.json" > "$d/n" && mv "$d/n" "$d/night.json"
  : > "$CTL/nightly.calls"
}

# =============================================================================
if section due "what runs, and what does not"; then
  new_case idle; past_night 2 old
  told --agents codex,pi
  assert_eq "nothing due: exit 0" "0" "$RC"
  assert_eq "nothing due drives nothing" "" "$(cat "$CTL/nightly.calls")"
  assert_eq "nothing due is recorded as idle, with an end time" "idle 0 true" "$(rec '"\(.outcome) \(.exit) \(.ended_at != "")"')"
  assert_contains "the reason names the verdict it rests on" "was green" "$(rec '.due[0].reason')"
  assert_eq "an idle night tells nobody" "0" "$(count notify)"
  assert_eq "an idle night opens nothing" "0" "$(creates)"

  new_case core; past_night 2 old; new_release
  sched --agents codex,pi
  assert_eq "a new release runs one core night, for that agent alone" "--versions latest --shared-host --agents codex --cells core --night-dir $NIGHT/core" "$(cat "$CTL/nightly.calls")"
  assert_eq "the verdict is recorded" "codex core 0.181.0 green true" "$(rec '.results[] | "\(.agent) \(.night) \(.version) \(.verdict) \(.concluded)"')"
  sched --agents codex,pi
  assert_eq "the next night finds that core night and is idle" "idle" "$(rec .outcome)"

  new_case both; past_night 8 old; new_release
  sched --agents codex,pi
  assert_eq "core and canary cells are two runs, core first" "codex core pi canary " "$(awk '{printf "%s %s ", $5, $7}' "$CTL/nightly.calls")"
  assert_eq "a canary run opens no pull request" "codex" "$(rec '[.prs[].agent] | join(",")')"

  new_case blocked; past_night 2 old; rm "$CTL/latest.codex"
  told --agents codex,pi
  assert_eq "a failed lookup beside an idle agent is exit 2, never idle" "2 could_not_run" "$RC $(rec .outcome)"
  assert_contains "a failed lookup is told, by name" "codex: the latest version could not be looked up" "$(cat "$CTL/notify.text")"
  assert_eq "a failed lookup drives nothing" "" "$(cat "$CTL/nightly.calls")"

  new_case blockedbeside; rm "$CTL/latest.codex"; echo 1.11.0 > "$CTL/latest.pi"
  sched --agents codex,pi
  assert_eq "the agent that could be looked up still runs" "pi core" "$(awk '{print $5, $7}' "$CTL/nightly.calls")"
  assert_eq "and the night is exit 2 though its cells are green" "2" "$RC"

  new_case duefails; : > "$CTL/due-fails"
  told --agents codex
  assert_eq "a judge that does not answer is exit 2, recorded and told" "2 true 1" "$RC $(rec '.ended_at != ""') $(count notify)"

  new_case nobuild # the scratch repository holds no Go code
  CASE_OF="" told --agents codex
  assert_eq "a judge that cannot be built is exit 2" "2 could_not_run" "$RC $(rec .outcome)"
  assert_contains "and is told, with the reason" "\`of\` could not be built" "$(cat "$CTL/notify.text")"

  new_case noagents
  told
  assert_eq "no --agents is refused" "2" "$RC"
  assert_contains "with the reason" "--agents is required" "$OUT"
  assert_eq "and leaves no record" "" "$NIGHT"

  new_case dry; new_release
  told --agents codex,pi --dry-run
  assert_eq "a dry run is exit 0" "0" "$RC"
  assert_contains "it says what is due" "codex: core: no concluded core night on 0.181.0" "$OUT"
  assert_contains "and shows the census" "census of codex core" "$OUT"
  assert_eq "it writes nothing and tells nobody" "/0/0" "$(ls "$NIGHTS")/$(count notify)/$(creates)"
  assert_lacks "and finds nothing missing" "nothing says how it ended" "$OUT"
  echo nocensus > "$CTL/night.core"
  told --agents codex,pi --dry-run
  assert_eq "a dry run whose census fails is exit 2" "2" "$RC"
fi

# =============================================================================
if section red "red, halted and unfinished nights"; then
  new_case red; new_release; echo red > "$CTL/cell.codex.basic-turn"
  told --agents codex
  assert_eq "a red night is exit 1" "1 red" "$RC $(rec .outcome)"
  assert_eq "a red night tells once" "1" "$(count notify)"
  assert_contains "the text names the cell and the version" "codex/basic-turn is red on 0.181.0" "$(cat "$CTL/notify.text")"
  assert_eq "a red night opens no pull request, and does not try to" "0 0" "$(creates) $(rec '.prs | length')"
  for _ in $(seq 1 100); do [[ -s "$CTL/annotate.text" ]] && break; sleep 0.1; done
  assert_eq "a red cell starts the annotator with the night's directory" "$NIGHT" "$(cat "$CTL/annotate.text" 2>&1)"
  assert_eq "and the record says only that" "started" "$(rec .annotation)"
  assert_eq "which finds a complete record" "red true started sent" "$(jq -r '"\(.outcome) \(.ended_at != "") \(.annotation) \(.notification.result)"' "$CTL/annotate.saw" 2>&1)"
  sched --agents codex
  assert_contains "the next night drives a red that nothing attributes to the version again" "was red (basic-turn), which nothing attributes to the version; core night 2 of at most 3" "$(rec '.due[0].reason')"
  sched --agents codex
  told --agents codex
  assert_eq "but not a fourth time" "skip 3" "$(rec '.due[0].decision') $(count nightly)"

  new_case annotatorfails; new_release; echo red > "$CTL/cell.codex.basic-turn"; : > "$CTL/annotate-fails"
  told --agents codex
  assert_eq "an annotator that fails changes nothing" "1 red started" "$RC $(rec '"\(.outcome) \(.annotation)"')"

  new_case noannotator; new_release; echo red > "$CTL/cell.codex.basic-turn"
  sched --agents codex
  assert_eq "no annotator is recorded as such" "not_configured" "$(rec .annotation)"
  new_case annotatorgone; new_release; echo red > "$CTL/cell.codex.basic-turn"
  IRRLICHT_NIGHTLY_ANNOTATE=/no/such/program sched --agents codex
  assert_eq "an annotator that is not there is recorded as not found" "not_found" "$(rec .annotation)"

  new_case login; new_release; echo 1.11.0 > "$CTL/latest.pi"; echo "the link is gone" > "$CTL/login.codex"
  told --agents codex,pi
  assert_eq "a damaged login is a red night though every cell held" "1 red" "$RC $(rec .outcome)"
  assert_contains "the text says that the version is not recorded, and why" "codex: 0.181.0 held every spec and is not recorded as verified: the night itself is red: codex's login: the link is gone" "$(cat "$CTL/notify.text")"
  assert_eq "the other agent of the night gets its pull request" "pi opened" "$(rec '.prs[] | "\(.agent) \(.result)"')"
  sched --agents codex,pi
  assert_eq "and only the one with the damaged login is driven again" "codex core, pi skip" "$(rec '[.due[] | "\(.agent) \(.decision)"] | join(", ")')"

  new_case refused; new_release; echo not_run > "$CTL/cell.codex.basic-turn"
  told --agents codex
  assert_eq "a night with a cell that could not run is exit 2" "2" "$RC"
  assert_contains "and says that the agent stays due" "codex: its core run was not concluded" "$(cat "$CTL/notify.text")"
  assert_lacks "the text holds no agent output" "AGENT-OUTPUT" "$(cat "$CTL/notify.text")"
  assert_eq "a NOT RUN cell opens no pull request" "0" "$(creates)"
  assert_eq "a night without a red cell starts no annotator" "not_needed 0" "$(rec .annotation) $(count annotate)"
  sched --agents codex
  assert_eq "it is due again" "core" "$(rec '.due[0].decision')"

  held_line() { grep '^Held every spec' "$CTL/notify.text"; }
  new_case redbeside; new_release; echo 1.11.0 > "$CTL/latest.pi"; echo red > "$CTL/cell.codex.basic-turn"
  told --agents codex,pi
  assert_eq "a red agent beside a green one is not told as held" "1 Held every spec: pi 1.11.0 (core cells)." "$RC $(held_line)"
  new_case refusedbeside; new_release; echo 1.11.0 > "$CTL/latest.pi"; echo not_run > "$CTL/cell.codex.basic-turn"
  told --agents codex,pi
  assert_eq "nor is one whose run was not concluded" "2 Held every spec: pi 1.11.0 (core cells)." "$RC $(held_line)"

  new_case notready; new_release; echo notready > "$CTL/night.core"
  told --agents codex
  assert_eq "a night where no agent could start is red" "1" "$RC"
  assert_contains "for having run nothing" "zero cells ran" "$(cat "$CTL/notify.text")"
  assert_eq "and has no red cell to annotate" "not_needed" "$(rec .annotation)"

  new_case halt; past_night 8 old; new_release; echo halt > "$CTL/night.core"
  told --agents codex,pi
  assert_eq "after a halted core night no canary cell is driven" "codex core" "$(awk '{print $5, $7}' "$CTL/nightly.calls")"
  assert_contains "a run held back by a halt is told" "pi: the canary cells were not started: the core night halted all live driving" "$(cat "$CTL/notify.text")"

  new_case abort; past_night 8 old; new_release; echo abort > "$CTL/night.core"
  told --agents codex,pi
  assert_eq "an aborted night is exit 2, and nothing follows it" "2 1" "$RC $(count nightly)"
  assert_contains "an aborted night is told" "codex: the core night refused to start or aborted (nightly.sh exit 2)" "$(cat "$CTL/notify.text")"

  # The ways in which a night that ran can end without a verdict.
  unjudged() { # <label> <what somebody must be told>
    told --agents codex
    assert_eq "$1 is exit 2, never idle or green" "2 could_not_run" "$RC $(rec .outcome)"
    assert_contains "$1 is told, with the reason" "$2" "$(cat "$CTL/notify.text")"
    assert_eq "$1 is told once and opens no pull request" "1 0" "$(count notify) $(creates)"
  }
  new_case reportfails; new_release; echo 2 > "$CTL/report-rc"
  unjudged "a night whose report fails" "codex: the core night could not be judged"
  new_case outcomefails; new_release; echo '., error("boom")' > "$CTL/outcome"
  unjudged "a night whose outcome fails" "codex: the core night could not be judged"
  new_case outcomeempty; new_release; echo empty > "$CTL/outcome"
  unjudged "a night whose outcome says nothing" "codex: the core night could not be judged"
  new_case outcomenobody; new_release; echo '[]' > "$CTL/outcome"
  unjudged "a night whose outcome names no agent" "codex: it was due a core run, and nothing says how it ended"

  new_case outcomeone; new_release; echo 1.11.0 > "$CTL/latest.pi"; echo 'map(select(.agent != "codex"))' > "$CTL/outcome"
  told --agents codex,pi
  assert_eq "one agent without a verdict beside a green one is exit 2" "2 could_not_run" "$RC $(rec .outcome)"
  assert_contains "and is told, by name" "codex: it was due a core run, and nothing says how it ended" "$(cat "$CTL/notify.text")"
  assert_lacks "the green one is not" "pi: it was due" "$(cat "$CTL/notify.text")"
  assert_eq "and gets its pull request" "pi opened" "$(rec '.prs[] | "\(.agent) \(.result)"')"

  new_case redandblocked; new_release; echo red > "$CTL/cell.codex.basic-turn"; rm "$CTL/latest.pi"
  told --agents codex,pi
  assert_eq "red wins over a blocked agent" "1" "$RC"
  assert_contains "and the text still names both" "pi: the latest version could not be looked up" "$(cat "$CTL/notify.text")"
fi

# =============================================================================
if section pr "the pull request that records a verified version"; then
  B=nightly/verified-codex-0.181.0
  new_case yellow; new_release; ref="$(git -C "$NREPO" rev-parse HEAD)"
  for c in session-start basic-turn; do echo yellow > "$CTL/cell.codex.$c"; done; echo flaky > "$CTL/cell.codex.auto-executed-tool-call"
  told --agents codex
  assert_eq "a night whose cells all held is exit 0" "0 yellow" "$RC $(rec .outcome)"
  assert_eq "it opens one pull request" "1" "$(creates)"
  assert_contains "as a draft against main" "pr create --draft --base main --head $B" "$(grep '^pr create' "$CTL/gh.calls")"
  assert_eq "which holds one commit on top of the night's ref" "$ref" "$(git -C "$CASE/origin.git" rev-parse "$B^" 2>&1)"
  assert_eq "that changes the catalog alone" "replaydata/agents/scenarios.json" "$(git -C "$CASE/origin.git" diff --name-only "$B^" "$B" 2>&1)"
  assert_eq "to the new verified version" "0.181.0" "$(git -C "$CASE/origin.git" show "$B:replaydata/agents/scenarios.json" 2>&1 | jq -r '.meta.verified_versions.codex')"
  assert_contains "its text lists a format change" "- \`session-start\`: \`transcript format changed: +key_paths a.b\`" "$(cat "$CTL/pr-body" 2>&1)"
  assert_contains "and a flaky cell" "- \`auto-executed-tool-call\`: \`flaky: attempt 1 was red" "$(cat "$CTL/pr-body" 2>&1)"
  assert_contains "a new pull request is told with its address" "New draft PR for codex 0.181.0: https://github.com/o/r/pull/7" "$(cat "$CTL/notify.text")"
  assert_eq "and recorded" "opened https://github.com/o/r/pull/7" "$(rec '.prs[] | "\(.result) \(.url)"')"
  assert_eq "the checkout is back on the night's ref, clean, without the branch" "$ref||" "$(git -C "$NREPO" rev-parse HEAD)|$(git -C "$NREPO" status --porcelain)|$(git -C "$NREPO" branch --list 'nightly/*')"
  assert_eq "the mutation suites the commit selects ran once, unbounded and without a notifier or an annotator" "--changed --chunk 1/1 notify=unset annotate=unset" "$(cat "$CTL/chunk.calls" 2>&1)"
  assert_contains "the push saw no notifier" "notify=unset" "$(cat "$CTL/push.calls")"
  assert_lacks "nothing is merged or marked ready" "pr merge" "$(cat "$CTL/gh.calls")"

  new_case branchexists; new_release; git -C "$CASE/origin.git" branch "$B" main
  told --agents codex
  assert_eq "a branch without a pull request is not touched, and is exit 2" "2 0 0 failed" "$RC $(creates) $(count push) $(rec '.prs[].result')"
  assert_contains "it is told, with what to do" "$B is on origin without a pull request: open one by hand, or delete the branch" "$(cat "$CTL/notify.text")"

  new_case prexists; new_release; git -C "$CASE/origin.git" branch "$B" main; echo '[{"number":3,"isCrossRepository":false}]' > "$CTL/pr-list"
  told --agents codex
  assert_eq "an earlier pull request opens none, exit 0" "0 0 exists" "$RC $(creates) $(rec '.prs[].result')"
  assert_contains "and says so" "$B had a pull request before" "$OUT"
  assert_eq "nothing new, so nobody is told" "0" "$(count notify)"

  new_case suitefails; new_release; echo 1 > "$CTL/chunk-rc"; ref="$(git -C "$NREPO" rev-parse HEAD)"
  told --agents codex
  assert_eq "a mutation suite that did not pass is exit 2, and nothing is pushed" "2 0 0" "$RC $(count push) $(creates)"
  assert_contains "it is told with that reason" "no pull request for codex 0.181.0: the mutation suites this commit selects did not pass (tools/preflight.sh --changed --chunk 1/1, exit 1)" "$(cat "$CTL/notify.text")"
  assert_eq "and the checkout is back" "$ref||" "$(git -C "$NREPO" rev-parse HEAD)|$(git -C "$NREPO" status --porcelain)|$(git -C "$NREPO" branch --list 'nightly/*')"

  new_case prunknown; new_release; echo 'not json' > "$CTL/pr-list"
  told --agents codex
  assert_eq "not knowing whether there is one is exit 2" "2 0 failed" "$RC $(creates) $(rec '.prs[].result')"

  new_case pushfails; new_release; echo 1 > "$CTL/push-rc"; ref="$(git -C "$NREPO" rev-parse HEAD)"
  told --agents codex
  assert_eq "a push that failed is exit 2 and opens none" "2 0" "$RC $(creates)"
  assert_contains "a push that failed is told" "no pull request for codex 0.181.0: tools/push-attested.sh did not push" "$(cat "$CTL/notify.text")"
  assert_contains "beside what held" "Held every spec: codex 0.181.0 (core cells)." "$(cat "$CTL/notify.text")"
  assert_eq "after it the checkout is back too" "$ref||" "$(git -C "$NREPO" rev-parse HEAD)|$(git -C "$NREPO" status --porcelain)|$(git -C "$NREPO" branch --list 'nightly/*')"

  new_case pushnostatus; new_release; echo 3 > "$CTL/push-rc"
  sched --agents codex
  assert_eq "a push without a status still gets its pull request" "0 1" "$RC $(creates)"

  new_case createfails; new_release; : > "$CTL/pr-create-fails"
  told --agents codex
  assert_eq "a branch without a pull request is exit 2" "2 failed" "$RC $(rec '.prs[].result')"
  assert_contains "and is told, because nothing else shows it" "$B is pushed, but no pull request could be opened" "$(cat "$CTL/notify.text")"

  new_case onabranch; new_release; git -C "$NREPO" switch -q main
  sched --agents codex
  assert_eq "a checkout on somebody's branch is not used" "2 0 main" "$RC $(creates) $(git -C "$NREPO" symbolic-ref --short HEAD)"
  new_case notonmain; new_release; git -C "$NREPO" commit -q --allow-empty -m "not on main"
  sched --agents codex
  assert_eq "nor is a commit that is not on main" "2 0" "$RC $(creates)"
  new_case dirty; new_release; echo "# an edit" >> "$NREPO/tools/lib/pr-exists.sh"
  told --agents codex
  assert_eq "nor is a checkout with a change nobody committed" "2 0 failed" "$RC $(creates) $(rec '.prs[].result')"
  assert_contains "which is told" "no pull request for codex 0.181.0: this checkout is not a clean" "$(cat "$CTL/notify.text")"
  assert_eq "the change is still there, and nothing was pushed" " M tools/lib/pr-exists.sh|0" "$(git -C "$NREPO" status --porcelain)|$(count push)"

  new_case noreturn; new_release; : > "$CTL/push-locks"
  told --agents codex
  assert_eq "a checkout that cannot go back to the night's ref is exit 2" "2 opened" "$RC $(rec '.prs[].result')"
  assert_contains "and is told" "the checkout could not go back from $B" "$(cat "$CTL/notify.text")"
fi

# =============================================================================
if section retry "a pull request that an earlier night could not open"; then
  B=nightly/verified-codex-0.181.0
  asked() { local n; n="$(grep -c "" "$CTL/gh.calls" 2>/dev/null)"; echo "${n:-0}"; }
  # missed <case>: a night whose cells all held and whose push failed. OLD is its name.
  missed() { new_case "$1"; new_release; echo 1 > "$CTL/push-rc"; told --agents codex; OLD="${NIGHT##*/}"; rm "$CTL/push-rc"; }

  missed again
  assert_eq "the first night fails and is told" "2 failed 1" "$RC $(rec '.prs[].result') $(count notify)"
  sched --agents codex --dry-run
  assert_contains "a dry run says what would be tried again" "codex: the pull request for 0.181.0 is still missing and is tried again, from $OLD" "$OUT"
  assert_eq "and tries nothing" "0 1" "$(creates) $(count push)"
  told --agents codex
  assert_eq "the next night opens it" "0 1 opened $OLD" "$RC $(creates) $(rec '.prs[] | "\(.result) \(.night)"')"
  assert_eq "without driving a cell" "1 0" "$(count nightly) $(rec '.results | length')"
  assert_eq "and is not idle" "green" "$(rec .outcome)"
  assert_contains "its text is the kept night's" "drove all 3 core cells of \`codex\` on 0.181.0" "$(cat "$CTL/pr-body" 2>&1)"
  assert_contains "the new pull request is told" "New draft PR for codex 0.181.0: https://github.com/o/r/pull/7" "$(cat "$CTL/notify.text")"
  asked_before="$(asked)"
  told --agents codex
  assert_eq "the night after that is idle, though nobody merged it" "0 idle 1" "$RC $(rec .outcome) $(creates)"
  assert_eq "and does not ask GitHub" "$asked_before" "$(asked)"

  missed twice; echo 1 > "$CTL/push-rc"
  told --agents codex
  assert_eq "a retry that fails is exit 2 and told again" "2 could_not_run 2" "$RC $(rec .outcome) $(count notify)"
  assert_contains "with the night whose cells held" "Held every spec: codex 0.181.0 (core cells of $OLD)." "$(cat "$CTL/notify.text")"
  rm "$CTL/push-rc"
  told --agents codex
  assert_eq "and the night after tries once more" "0 1 1" "$RC $(creates) $(count nightly)"

  missed killed; jq '.results = [] | .prs = [] | .problems = [] | .ended_at = ""' "$REC" > "$CASE/r" && cp "$CASE/r" "$REC"
  told --agents codex
  assert_eq "a night that was killed between its cells and its pull request is made up for" "0 1 $OLD" "$RC $(creates) $(rec '.prs[].night')"

  new_case killedatpush; new_release; : > "$CTL/push-kills"
  told --agents codex; rm "$CTL/push-kills"
  assert_eq "a night killed in the gates leaves its branch and no end time" "137 $B " "$RC $(git -C "$NREPO" symbolic-ref --short HEAD) $(rec .ended_at)"
  # The next night runs in a worktree of its own (tools/nightly-agents-run.sh).
  killed="$NREPO"; git -C "$killed" worktree add -q --detach "$CASE/next" origin/main; NREPO="$CASE/next"
  told --agents codex
  assert_eq "the next one does not touch that branch" "2 0 failed" "$RC $(creates) $(rec '.prs[].result')"
  assert_contains "and tells what to do" "a local branch $B exists and is not on origin: delete it" "$(cat "$CTL/notify.text")"
  git -C "$killed" switch -q --detach && git -C "$killed" branch -q -D "$B"
  told --agents codex
  assert_eq "when it is deleted, the pull request is opened" "0 1 opened" "$RC $(creates) $(rec '.prs[].result')"

  missed redsince; jq '.started_at = (now - 8 * 86400 | floor | todateiso8601)' "$NIGHTS/$OLD/core/night.json" > "$CASE/n" && cp "$CASE/n" "$NIGHTS/$OLD/core/night.json"
  echo red > "$CTL/cell.codex.basic-turn"
  told --agents codex
  assert_eq "none is opened in a night whose canary turned red" "codex canary|1 red 0 0" "$(tail -n1 "$CTL/nightly.calls" | awk '{print $5, $7}')|$RC $(rec .outcome) $(creates) $(rec '.prs | length')"
  assert_contains "the output says so" "codex: the pull request for 0.181.0 waits: a cell is red on it tonight" "$OUT"
  told --agents codex
  assert_eq "nor in the night after it" "0 idle 0" "$RC $(rec .outcome) $(creates)"

  missed byhand; echo '[{"number":3,"isCrossRepository":false}]' > "$CTL/pr-list"
  told --agents codex
  assert_eq "a pull request that somebody opened by hand is found, and nobody told" "0 0 exists 1" "$RC $(creates) $(rec '.prs[].result') $(count notify)"
  told --agents codex
  assert_eq "once" "idle" "$(rec .outcome)"

  missed recorded
  (cd "$NREPO" && "$REAL_OF" agent update --id codex --verified-version 0.181.0 && git commit -qam recorded && git push -q origin HEAD:main) >/dev/null 2>&1 || fail "the case could not be made" "a recorded version" ""
  told --agents codex
  assert_eq "a version that is recorded by now is left alone" "0 idle 0" "$RC $(rec .outcome) $(creates)"

  missed superseded; echo 0.182.0 > "$CTL/latest.codex"
  told --agents codex
  assert_eq "a version that is no longer the latest gives way to the new one" "0 0.182.0" "$RC $(rec '[.prs[].version] | join(",")')"

  # What settles one pull request must be its own: a night opened another one, and
  # the push of this one fails the night after.
  after_another() { # <label> <agents> <agent> <version>
    echo 1 > "$CTL/push-rc"; told --agents "$2"; rm "$CTL/push-rc"
    assert_eq "$1: the push fails" "2 $3 $4 failed 1" "$RC $(rec '.prs[] | "\(.agent) \(.version) \(.result)"') $(creates)"
    told --agents "$2"
    assert_eq "$1: the next night opens it" "0 $3 $4 opened 2" "$RC $(rec '.prs[] | "\(.agent) \(.version) \(.result)"') $(creates)"
  }
  new_case oldversion; new_release; told --agents codex; echo 0.182.0 > "$CTL/latest.codex"
  after_another "an older version has its pull request" codex codex 0.182.0
  new_case otheragent; new_release; told --agents codex; echo 0.181.0 > "$CTL/latest.pi"
  after_another "another agent has one for the same version" codex,pi pi 0.181.0

  new_case nopr; new_release; : > "$CTL/pr-create-fails"
  told --agents codex; rm "$CTL/pr-create-fails"
  told --agents codex
  assert_eq "a branch that got no pull request stays as it is" "2 failed 1" "$RC $(rec '.prs[].result') $(count push)"
  assert_contains "and is told until somebody acts" "$B is on origin without a pull request" "$(cat "$CTL/notify.text")"
  git -C "$CASE/origin.git" branch -q -D "$B"
  told --agents codex
  assert_eq "when it is deleted, the next night opens one" "0 opened" "$RC $(rec '.prs[].result')"

  missed beside; echo 1.11.0 > "$CTL/latest.pi"
  told --agents codex,pi
  assert_eq "a retry runs beside a core night of another agent" "pi core|pi $(rec .night),codex $OLD" "$(tail -n1 "$CTL/nightly.calls" | awk '{print $5, $7}')|$(rec '[.prs[] | "\(.agent) \(.night)"] | join(",")')"
fi

# =============================================================================
if section notify "the notifier"; then
  new_case unset; new_release; echo red > "$CTL/cell.codex.basic-turn"
  sched --agents codex
  assert_contains "without a notifier the output says that nothing was sent" "IRRLICHT_NIGHTLY_NOTIFY is not set, so nothing was sent" "$OUT"
  assert_eq "and so does the record" "not_configured" "$(rec .notification.result)"

  new_case notifierfails; new_release; : > "$CTL/notify-fails"
  told --agents codex
  assert_eq "a notifier that fails makes a green night exit 2" "2 could_not_run failed" "$RC $(rec '"\(.outcome) \(.notification.result)"')"

  new_case long; echo 0.181.0 > "$CTL/latest.codex"; rm "$CTL/latest.pi"
  # A reason that names the home folder, and is longer than the limit.
  jq --arg x "$HOME/$(printf 'x%.0s' $(seq 1 1200))" '.meta.release_sources.pi = {kind: $x}' "$NREPO/replaydata/agents/scenarios.json" > "$CASE/s" && cp "$CASE/s" "$NREPO/replaydata/agents/scenarios.json"
  told --agents codex,pi
  assert_eq "the notifier gets one argument of at most 900 characters" "1 900" "$(cat "$CTL/notify.calls") $(wc -m < "$CTL/notify.text" | tr -d ' ')"
  assert_lacks "with no home path in it" "$HOME" "$(cat "$CTL/notify.text")"
fi

# =============================================================================
if section check "the dead-man check"; then
  check_case() { # <label> <want rc> <want text> [args...]: one --check, and who was told
    local label="$1" want="$2" text="$3" told_n=1
    shift 3
    [[ "$want" != 0 ]] || told_n=0
    rm -f "$CTL/notify.calls"
    told --check "$@"
    assert_eq "$label: exit, and how often somebody is told" "$want $told_n" "$RC $(count notify)"
    assert_contains "$label: says why" "$text" "$OUT"
  }
  record() { mkdir -p "$NIGHTS/$1-scheduled"; printf '%s\n' "$2" > "$NIGHTS/$1-scheduled/scheduled.json"; }
  ended() { jq -n --argjson h "$1" '{ended_at: (now - $h * 3600 | floor | todateiso8601)}'; }
  new_case check
  check_case "an empty directory" 1 "no scheduled night is on record"
  mkdir "$NIGHTS/20261224T000000Z"
  check_case "only a night started by hand" 1 "no scheduled night is on record"
  record 20261224T010000Z "$(ended 25)"
  check_case "a night 25 hours ago" 0 "ended within the last 26 hours"
  check_case "a narrower window" 1 "ended 25 hours ago" --max-age-hours 24
  record 20261224T010000Z "$(ended 27)"
  check_case "a stale night" 1 "ended 27 hours ago"
  record 20261224T010000Z "$(ended -2)"
  check_case "an end in the future" 1 "ended in the future"
  record 20261224T010000Z "$(ended 1)"; record 20261224T020000Z '{"ended_at": ""}'
  check_case "a newer night that never ended" 1 "20261224T020000Z-scheduled, started and never ended"
  record 20261224T020000Z '{"ended_at": '
  check_case "a record that does not parse" 1 "does not parse"
  record 20261224T020000Z '{}'
  check_case "a record without an end time" 1 "does not parse"
  record 20261224T020000Z '{"ended_at": "soon"}'
  check_case "an end time that is none" 1 "does not parse"
  rm "$NIGHTS/20261224T020000Z-scheduled/scheduled.json"
  check_case "a night without a record" 1 "left no record"
  rm -rf "$NIGHTS"
  check_case "no directory" 1 "no scheduled night is on record"
  : > "$CTL/notify-fails"
  told --check
  assert_eq "a notifier that fails does not make it pass" "1" "$RC"
  told --check --max-age-hours 0
  assert_eq "a window of nothing is refused" "2" "$RC"
  # The scheduler runs the file by content, where \$0 names no folder.
  RC=0; OUT="$(cd "$TMP" && IRRLICHT_ONBOARD_NIGHTS_DIR="$NIGHTS" "$BASH" -c "$(cat "$SCHEDULED")" nightly-scheduled --check 2>&1)" || RC=$?
  assert_eq "run by content it answers the same" "1" "$RC"
  assert_contains "and for the same reason" "no scheduled night is on record" "$OUT"
fi

# =============================================================================
if section joined "a scheduled night over the real nightly.sh"; then
  cat > "$STUBS/run-cell.sh" <<'EOS'
#!/usr/bin/env bash
b="$IRRLICHT_ONBOARD_RUNS_DIR/$1/$2-1"; mkdir -p "$b"; readlink "$CODEX_HOME/auth.json" >> "$CTL/logins"
v="$(codex --version | awk '{print $2}')"
jq -n --arg s "$2" --arg v "$v" '{verdict: "STAGED", error: "", scenario: $s, agent_cli_version_start: $v, agent_cli_version_end: $v}' > "$b/run-manifest.json"
EOS
  cat > "$STUBS/agent-install.sh" <<'EOS'
#!/usr/bin/env bash
if [[ "$1" == --env ]]; then echo "none known: stub"; exit 0; fi
bin="$CTL/prefix/$2/bin"; mkdir -p "$bin"; printf '#!/bin/sh\necho "codex-cli %s"\n' "$2" > "$bin/codex"; chmod +x "$bin/codex"; echo "$bin"
EOS
  echo 'agent_preflight() { echo ok; }' > "$STUBS/preflight.sh"
  chmod +x "$STUBS/run-cell.sh" "$STUBS/agent-install.sh"
  new_case joined; new_release
  mkdir -p "$HOME/.codex"; echo '{"tokens": "made up"}' > "$HOME/.codex/auth.json"
  : > "$NREPO/replaydata/agents/codex/driver.sh"; git -C "$NREPO" add -A; git -C "$NREPO" commit -q -m driver; git -C "$NREPO" push -q origin HEAD:main
  joined() {
    RC=0; await_free_name
    OUT="$(IRRLICHT_ONBOARD_NIGHTS_DIR="$NIGHTS" NIGHTLY_REPO_ROOT="$NREPO" NIGHTLY_OF="$STUBS/of" NIGHTLY_RUN_CELL="$STUBS/run-cell.sh" \
      NIGHTLY_AGENT_PREFLIGHT_LIB="$STUBS/preflight.sh" NIGHTLY_AGENT_INSTALL="$STUBS/agent-install.sh" IRRLICHT_NIGHTLY_NOTIFY="$STUBS/notify" NIGHTLY_HOMES_PARENT="$TMP" \
      PATH="$STUBS/bin:$PATH" "$BASH" "$SCHEDULED" "$@" 2>&1)" || RC=$?
    NIGHT="$(find "$NIGHTS" -mindepth 1 -maxdepth 1 -name '*-scheduled' 2>/dev/null | sort | tail -n1)"; REC="$NIGHT/scheduled.json"
  }
  joined --agents codex --dry-run
  assert_eq "the dry run is exit 0 and leaves nothing" "0 " "$RC $(ls "$NIGHTS")"
  assert_contains "and prints the census of the real driver" "READY: 3 cell(s)" "$OUT"
  joined --agents codex
  assert_eq "a night of green cells is exit 0" "0 green" "$RC $(rec .outcome)"
  [[ "$RC" == 0 ]] || printf '%s\n' "$OUT" | sed 's/^/      | /'
  assert_eq "it ran every core cell on the new version" "3 0.181.0" "$(jq -r '.cells | length' "$NIGHT/core/report.json") $(jq -r .version_start "$NIGHT/core/cells.jsonl" | sort -u)"
  assert_eq "each with the login linked in" "$HOME/.codex/auth.json" "$(sort -u "$CTL/logins")"
  assert_eq "and the login was checked afterwards" "ok" "$(jq -r '.agents[0].login' "$NIGHT/core/night.json")"
  assert_eq "it opened the draft and told somebody" "1 1" "$(creates) $(count notify)"
  joined --agents codex
  assert_eq "the next night has nothing to do" "0 idle" "$RC $(rec .outcome)"
fi

if [[ $fails -gt 0 ]]; then
  echo "nightly-scheduled_test: $fails FAILED"
  exit 1
fi
echo "nightly-scheduled_test: ALL PASS"
