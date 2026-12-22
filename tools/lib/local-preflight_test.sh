#!/usr/bin/env bash
# local-preflight_test.sh — hold tools/lib/local-preflight.sh (#2239) to the
# `local-preflight` contract, and the real covered-gate list to its rules.
#
#   1. the poster, against throwaway git repositories with a local bare remote
#      and a stubbed `gh` that logs every call: a green run posts exactly one
#      status in the documented format; every failed precondition posts
#      nothing and is named. CACHED counts as a pass; SKIP, TIMEOUT, NOT RUN,
#      FAIL, a missing row and a self-skip do not; another host's rows and an
#      excluded row bind nothing.
#   2. the list parser refuses each malformed shape it knows.
#   3. the real tools/lib/local-preflight-covered.tsv: valid; the host map the
#      maintainer decided (2026-12-20); a row for every host and every CI
#      step or job it describes; each row's gate run by preflight.sh in its
#      group; each covered gate declared in gate-inputs.sh or run every time;
#      and no host covering a gate that runs a shell-lib runner.
#
# Parts 1 and 2 test checks this change ADDS. tools/lib/local-preflight-mutations_test.sh
# breaks each parser rule, and each poster refusal a precondition can trip, in
# turn and requires this file to go red (its header names the arms it leaves
# out). Part 3 is a lock on the stored contract; it passes by
# construction today.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }

# shellcheck source=local-preflight.sh
. tools/lib/local-preflight.sh || { echo "FAIL: cannot source tools/lib/local-preflight.sh" >&2; exit 1; }

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; rc=1; }
indent() { sed 's/^/      | /'; }

TMP=$(mktemp -d -t local-preflight) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
BIN="$TMP/bin"
mkdir -p "$BIN"

# The gh stub: every call is logged; `api user` answers STUB_LOGIN (fails when
# it is empty); a POST is recorded one line per call, tab-separated argv, and
# exits STUB_POST_RC. Anything else fails, so an unexpected call is visible.
cat >"$BIN/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_GH_LOG"
if [ "${1:-}" = api ] && [ "${2:-}" = user ]; then
  [ -n "${STUB_LOGIN:-}" ] || exit 1
  printf '%s\n' "$STUB_LOGIN"
  exit 0
fi
if [ "${1:-}" = api ] && [ "${2:-}" = -X ] && [ "${3:-}" = POST ]; then
  line=POST
  for a in "${@:4}"; do line="$line	$a"; done
  printf '%s\n' "$line" >>"$STUB_GH_POSTS"
  echo "posted: stub"
  exit "${STUB_POST_RC:-0}"
fi
exit 3
STUB
chmod +x "$BIN/gh"

FIXTURE="$TMP/list.tsv"
printf '%s\n' \
  '# a fixture list' \
  'format	v1' \
  'host	hosta	login-a' \
  'host	hostb	login-b' \
  'host	hostc	login-c' \
  'gate	hosta	t.yml/j/One	go	gate one	covered	probed' \
  'gate	hosta	t.yml/j/Two	skills	gate two	covered	probed' \
  'gate	hosta	t.yml/j/Three	go	gate three	excluded	cannot run here' \
  'gate	hostb	t.yml/j/Three	go	gate three	covered	probed' \
  'gate	hostc	t.yml/j/One	go	gate one	excluded	not probed' >"$FIXTURE"
# The hash computed here independently of the library, so a library hashing
# the wrong bytes cannot agree with itself.
WANT_HASH=$( (shasum -a 256 2>/dev/null || sha256sum) <"$FIXTURE" | cut -c1-12)
[[ "$WANT_HASH" =~ ^[0-9a-f]{12}$ ]] || { echo "FAIL: cannot hash the fixture list ($WANT_HASH)" >&2; exit 1; }

# mkrepo <dir> — a work repo on branch feat/x carrying the fixture list,
# pushed to a bare remote beside it. Sets WORK.
mkrepo() {
  local d="$1"
  mkdir -p "$d" || return 1
  git -c init.defaultBranch=main init -q --bare "$d/remote.git" &&
    git -c init.defaultBranch=feat/x init -q "$d/work" &&
    git -C "$d/work" config user.email t@example.invalid &&
    git -C "$d/work" config user.name t &&
    git -C "$d/work" config commit.gpgsign false &&
    mkdir -p "$d/work/tools/lib" &&
    cp "$FIXTURE" "$d/work/$LOCAL_PREFLIGHT_LIST" &&
    echo readme >"$d/work/README" &&
    git -C "$d/work" add -A && git -C "$d/work" commit -qm base &&
    git -C "$d/work" remote add origin "$d/remote.git" &&
    git -C "$d/work" push -q -u origin feat/x 2>/dev/null || return 1
  WORK="$d/work"
}

N=0
# post_case [VAR=value ...] — run local_preflight_post on WORK with the
# defaults below, any VAR=value overriding them (P_RESULTS, P_SCOPE, P_SKIPS,
# P_START, STUB_LOGIN, STUB_POST_RC, and MUTATION_FIXTURES_STRICT= to unset
# strictness). Leaves OUT, ST, POSTS (the POST lines) and NPOSTS.
post_case() {
  N=$((N + 1))
  local log="$TMP/gh.$N.log" posts="$TMP/posts.$N.log"
  : >"$log"
  : >"$posts"
  local start
  start=$(git -C "$WORK" rev-parse HEAD)
  OUT=$(
    export PATH="$BIN:$PATH" STUB_GH_LOG="$log" STUB_GH_POSTS="$posts" STUB_LOGIN=login-a \
      MUTATION_FIXTURES_STRICT=1 P_RESULTS="$RESULTS" P_SCOPE=full P_SKIPS="$SKIPS" P_START="$start"
    for kv in "$@"; do export "${kv?}"; done
    local_preflight_post "$WORK" "$P_RESULTS" "$P_SCOPE" "$P_SKIPS" "$P_START" 2>&1
  )
  ST=$?
  # Loud when the stub's post log is gone: zero posts counted from a missing
  # file would read as "nothing posted", the very answer every refusal wants.
  if [[ ! -e "$posts" ]]; then
    fail "case $N: the gh stub's post log $posts is missing — cannot count posts"
    NPOSTS=unknown
    return
  fi
  POSTS=$(cat "$posts")
  NPOSTS=$(grep -c . "$posts")
}

# refused <label> <needle> — the last case posted nothing, exited non-zero
# and named <needle>.
refused() {
  if [[ "$ST" != 0 && "$NPOSTS" == 0 ]] && grep -qF -- "$2" <<<"$OUT"; then
    pass "$1: nothing posted, and it says '$2'"
  else
    fail "$1: expected a refusal naming '$2' with nothing posted; got exit $ST and $NPOSTS post(s)"
    indent <<<"$OUT" >&2
  fi
}

# posted <label> — the last case exited 0 and posted exactly once.
posted() {
  if [[ "$ST" == 0 && "$NPOSTS" == 1 ]]; then
    pass "$1: exactly one status posted"
  else
    fail "$1: expected exactly one post and exit 0; got exit $ST and $NPOSTS post(s)"
    indent <<<"$OUT" >&2
  fi
}

RESULTS="$TMP/results.tsv"
SKIPS="$TMP/skips"
printf '%s\n' 'gate one	PASS' 'gate two	CACHED' 'gate three	FAIL' 'an uncovered gate	FAIL' >"$RESULTS"
: >"$SKIPS"

echo "== 1. the poster =="
mkrepo "$TMP/r1" || { echo "FAIL: cannot build the throwaway repository" >&2; exit 1; }
HEAD1=$(git -C "$WORK" rev-parse HEAD)

post_case
posted "green: hosta, both covered gates PASS or CACHED, its excluded gate FAIL"
want_desc="v1 host=hosta covered=$WANT_HASH gates=2"
IFS=$'\t' read -r -a f <<<"$POSTS"
if [[ "${f[1]:-}" == "repos/{owner}/{repo}/statuses/$HEAD1" ]]; then
  pass "green: posted to repos/{owner}/{repo}/statuses/<HEAD>"
else
  fail "green: posted to '${f[1]:-}', want repos/{owner}/{repo}/statuses/$HEAD1"
fi
for want in "state=success" "context=local-preflight" "description=$want_desc"; do
  if grep -qF -- "	$want	" <<<"$POSTS	" || grep -qF -- "	$want" <<<"$POSTS"; then
    pass "green: the POST carries $want"
  else
    fail "green: the POST does not carry $want: $POSTS"
  fi
done
if printf '%s\n' "$want_desc" | grep -Eq "$LOCAL_PREFLIGHT_DESC_RE" && [[ ${#want_desc} -le 140 ]]; then
  pass "green: the description matches LOCAL_PREFLIGHT_DESC_RE and fits 140 characters"
else
  fail "green: '$want_desc' does not match LOCAL_PREFLIGHT_DESC_RE or is over 140 characters"
fi

printf '%s\n' 'gate three	PASS' >"$TMP/results-b.tsv"
post_case STUB_LOGIN=login-b "P_RESULTS=$TMP/results-b.tsv"
posted "another host: hostb covers only gate three, which hosta excludes"
grep -qF "description=v1 host=hostb covered=$WANT_HASH gates=1" <<<"$POSTS" &&
  pass "another host: the description names hostb and gates=1" ||
  fail "another host: unexpected description: $POSTS"

echo "-- clean tree"
echo scratch >"$WORK/untracked.txt"
post_case
refused "an untracked file" "clean tree"
rm -f "$WORK/untracked.txt"
echo edit >>"$WORK/README"
post_case
refused "an uncommitted edit" "clean tree"
git -C "$WORK" checkout -q -- README

echo "-- pushed HEAD"
echo more >"$WORK/more.txt"
git -C "$WORK" add -A && git -C "$WORK" commit -qm more
post_case
refused "a commit the remote does not have" "Push it first"
git -C "$WORK" push -q origin feat/x 2>/dev/null
post_case "P_START=$HEAD1"
refused "HEAD moved since the gates ran" "the gates ran on"
git -C "$WORK" checkout -q -b feat/never-pushed
post_case
refused "a branch the remote does not have" "has no branch feat/never-pushed"
git -C "$WORK" checkout -q feat/x
git -C "$WORK" checkout -q --detach
post_case
refused "a detached HEAD" "detached"
git -C "$WORK" checkout -q feat/x
git -C "$WORK" remote set-url origin "$TMP/no-such-remote.git"
post_case
refused "a remote that cannot be asked" "could not ask"
git -C "$WORK" remote set-url origin "$TMP/r1/remote.git"
# A branch whose upstream is another local branch has remote `.`: asking `.`
# for the branch reads this repository, so HEAD would always look pushed.
git -C "$WORK" checkout -q --track -b local-x feat/x 2>/dev/null
post_case
refused "a branch tracking a local branch (remote '.')" "not a configured remote"
git -C "$WORK" checkout -q feat/x
post_case
posted "back to green after the pushed-HEAD cases"

echo "-- strict, scope and host"
post_case MUTATION_FIXTURES_STRICT=
refused "MUTATION_FIXTURES_STRICT unset" "strict"
post_case MUTATION_FIXTURES_STRICT=yes
refused "MUTATION_FIXTURES_STRICT=yes rather than 1" "strict"
post_case P_SCOPE=changed
refused "a --changed (scoped) run" "was scoped (changed)"
post_case STUB_LOGIN=somebody-else
refused "a login the list does not map" "maps to no host"
post_case STUB_LOGIN=
refused "gh api user failing" "did not answer"
post_case STUB_LOGIN=login-c
refused "a host that covers nothing" "covers no gate"

echo "-- all passed"
for bad in FAIL SKIP TIMEOUT "NOT RUN"; do
  printf '%s\n' "gate one	$bad" 'gate two	PASS' >"$TMP/results-$N.tsv"
  post_case "P_RESULTS=$TMP/results-$N.tsv"
  refused "a covered gate reporting $bad" "gate one (group go): $bad"
done
printf '%s\n' 'gate two	PASS' >"$TMP/results-missing.tsv"
post_case "P_RESULTS=$TMP/results-missing.tsv"
refused "a covered gate with no row" "gate one (group go): no row"
post_case "P_RESULTS=$TMP/no-such-results.tsv"
refused "an unreadable results table" "cannot be read"
printf '%s\t%s\n' "x-mutations_test.sh" "no XCTest on this host" >"$TMP/skips-one"
post_case "P_SKIPS=$TMP/skips-one"
refused "a file that skipped itself inside a covered gate" "skipped themselves"
post_case "P_SKIPS=$TMP/no-such-skips"
refused "a missing self-skip log" "self-skip log"
post_case STUB_POST_RC=1
if [[ "$ST" != 0 ]] && grep -qF "the POST itself failed" <<<"$OUT"; then
  pass "a failing POST is reported as not posted"
else
  fail "a failing POST: exit $ST, output: $OUT"
fi

echo "-- the list"
printf 'not\ta list\n' >"$WORK/$LOCAL_PREFLIGHT_LIST"
git -C "$WORK" commit -qam broken && git -C "$WORK" push -q origin feat/x 2>/dev/null
post_case
refused "a malformed list" "covered-gate list cannot be read or is malformed"

echo "== 2. the list parser =="
# check_bad <label> <needle> <lines...> — the list check refuses these lines.
check_bad() {
  local label="$1" needle="$2" out st=0
  shift 2
  printf '%s\n' "$@" >"$TMP/bad.tsv"
  out=$(local_preflight_list_check "$TMP/bad.tsv" 2>&1) || st=$?
  if [[ "$st" == 2 ]] && grep -qF -- "$needle" <<<"$out"; then
    pass "refuses $label"
  else
    fail "accepts $label (exit $st, wanted 2 naming '$needle'): $out"
  fi
}
H='host	h	l'
check_bad "a list with no format record" "the first record must be" "$H"
check_bad "format v2" "the first record must be" 'format	v2'
check_bad "a second format record" "a second format record" 'format	v1' 'format	v1'
check_bad "a host record with 4 fields" "3 fields" 'format	v1' 'host	h	l	x'
check_bad "an upper-case host id" "is not [a-z0-9-]" 'format	v1' 'host	H	l'
check_bad "a login that is not a GitHub login" "is not a GitHub login" 'format	v1' 'host	h	bad_login'
check_bad "a host declared twice" "declared twice" 'format	v1' "$H" 'host	h	m'
check_bad "a login mapped twice" "mapped twice" 'format	v1' "$H" 'host	k	l'
check_bad "a gate row before its host" "no host record above it" 'format	v1' 'gate	h	c	go	g	covered	r' "$H"
check_bad "a gate row with 6 fields" "7 fields" 'format	v1' "$H" 'gate	h	c	go	g	covered'
check_bad "an empty ci-check" "empty ci-check or gate" 'format	v1' "$H" 'gate	h		go	g	covered	r'
check_bad "an empty gate" "empty ci-check or gate" 'format	v1' "$H" 'gate	h	c	go		covered	r'
check_bad "a group that is not [a-z]" "a group that is not [a-z]" 'format	v1' "$H" 'gate	h	c	Go	g	covered	r'
check_bad "a status that is neither" "neither covered nor excluded" 'format	v1' "$H" 'gate	h	c	go	g	maybe	r'
check_bad "an empty reason" "without a reason" 'format	v1' "$H" 'gate	h	c	go	g	covered	'
check_bad "a ci-check listed twice for one host" "twice" 'format	v1' "$H" 'gate	h	c	go	g	covered	r' 'gate	h	c	go	g2	covered	r'
check_bad "an unknown record kind" "unknown record kind" 'format	v1' 'hots	h	l'
check_bad "an empty file" "no \`format\` record" '# only a comment'
out=$(local_preflight_list_check "$TMP/no-such-list.tsv" 2>&1) && fail "accepts a missing list" ||
  { grep -qF "cannot read" <<<"$out" && pass "refuses a missing list" || fail "a missing list: $out"; }
long=$(printf 'h%.0s' $(seq 1 140))
if local_preflight_description "$long" "$WANT_HASH" 1 >/dev/null 2>&1; then
  fail "a description over 140 characters was accepted"
else
  pass "a description over 140 characters is refused"
fi

echo "== 3. the real covered-gate list =="
LIST="$LOCAL_PREFLIGHT_LIST"
if local_preflight_list_check "$LIST"; then
  pass "$LIST is valid"
else
  fail "$LIST is malformed"
fi
for pair in "factory not-ingo" "maintainer-mac ingo-eichhorst"; do
  set -- $pair
  got=$(local_preflight_host_for_login "$LIST" "$2") || got=""
  [[ "$got" == "$1" ]] && pass "login $2 attests for host $1" ||
    fail "login $2 maps to '${got}', want host $1 (the maintainer's decision, 2026-12-20)"
done
hosts=$(awk -F '\t' '$1 == "host" { print $2 }' "$LIST")
[[ $(grep -c . <<<"$hosts") -eq 2 ]] && pass "two hosts, no more" || fail "hosts: $(tr '\n' ' ' <<<"$hosts")"

# The CI checks the list must describe: every step of test.yml's go-test job
# but its three setup steps, and macos-swift.yml's two pull_request jobs.
SETUP_STEPS="Checkout code|Set up Go|Set up Node"
steps=$(sed -n 's/^      - name: //p' .github/workflows/test.yml)
for s in "Checkout code" "Set up Go" "Set up Node"; do
  grep -qxF "$s" <<<"$steps" || fail "test.yml has no step '$s' — the setup-step exclusion is stale"
done
want_checks=$(grep -vxE "$SETUP_STEPS" <<<"$steps" | sed 's#^#test.yml/go-test/#')
jobs=$(awk '/^jobs:$/ { j = 1; next } j && /^[^ #]/ { j = 0 } j && /^  [a-z][a-z0-9-]*:$/ { sub(/^  /, ""); sub(/:$/, ""); print }' .github/workflows/macos-swift.yml | tr '\n' ' ')
[[ "$jobs" == "swift-build swift-test swift-snapshot-evidence " ]] &&
  pass "macos-swift.yml's jobs are swift-build, swift-test and the dispatch-only swift-snapshot-evidence" ||
  fail "macos-swift.yml's jobs changed ($jobs): give a new pull_request job a row for every host"
want_checks=$(printf '%s\nmacos-swift.yml/swift-build\nmacos-swift.yml/swift-test\n' "$want_checks")
[[ $(grep -c . <<<"$want_checks") -ge 10 ]] || fail "read only $(grep -c . <<<"$want_checks") CI checks — the parser is stale"
while IFS= read -r h; do
  have=$(awk -F '\t' -v h="$h" '$1 == "gate" && $2 == h { print $3 }' "$LIST" | sort)
  if [[ "$have" == "$(sort <<<"$want_checks")" ]]; then
    pass "host $h has exactly one row per CI check ($(grep -c . <<<"$have"))"
  else
    fail "host $h's rows do not match the CI checks:"
    diff <(sort <<<"$want_checks") <(printf '%s\n' "$have") | sed 's/^< /  missing: /; s/^> /  extra:   /' >&2
  fi
done <<<"$hosts"

# Every row's gate is a gate preflight.sh runs inside its group's
# `if want <group>` block(s), with or without a further `&& <condition>`
# (the tools group's phase-1 gates are `if want tools && <not --chunk>`).
blocks=$(awk '
  /^if want [a-z]+(; then| && .*; then)$/ { g = $3; sub(/;$/, "", g); inblk = 1; next }
  inblk && /^fi$/ { inblk = 0; next }
  inblk { print g "\t" $0 }' tools/preflight.sh)
[[ -n "$blocks" ]] || fail "could not read any 'if want <group>' block off tools/preflight.sh"
bad_rows=0
while IFS=$'\t' read -r kind h check group gate _; do
  [[ "$kind" == gate ]] || continue
  if ! awk -F '\t' -v g="$group" '$1 == g { print $2 }' <<<"$blocks" | grep -qF "\"$gate\""; then
    fail "row $h / $check: preflight.sh runs no gate \"$gate\" in group $group"
    bad_rows=1
  fi
done < <(grep -v '^#' "$LIST")
[[ "$bad_rows" == 0 ]] && pass "every row's gate is a gate preflight.sh runs in that group"

# A covered gate has a gate-inputs.sh row, so it can be CACHED, or is one the
# table runs every time (cheap by its own comment). Never undeclared.
# shellcheck source=gate-ledger.sh
. tools/lib/gate-ledger.sh && . tools/lib/gate-inputs.sh ||
  { echo "FAIL: cannot source the ledger libraries" >&2; exit 1; }
while IFS=$'\t' read -r h check group gate; do
  st=0
  gate_inputs "$gate" || st=$?
  case "$st" in
    0 | 1) pass "covered $h / $gate: gate-inputs.sh answers $st" ;;
    *) fail "covered $h / $gate: gate-inputs.sh has no row for it (answer $st), so it can never be CACHED" ;;
  esac
done < <(awk -F '\t' '$1 == "gate" && $6 == "covered" { print $2 "\t" $3 "\t" $4 "\t" $5 }' "$LIST")

# A gate that runs a shell-lib runner can pass with files that skipped
# themselves inside it. An attest run sees that and records nothing, but a
# record from any other strict run carries no trace of it (#2238's ledger keeps
# none), and the next attest run would read it CACHED. So no host may cover
# such a gate until the ledger keeps self-skips. Derived from preflight.sh: the
# gates whose command is the tools/lib suite, the mutation suites (#2237) or
# the recording-rig smoke test, the three shell_lib_suite_run callers
# preflight.sh runs (git grep shell_lib_suite_run lists them); the exact-set
# check fails loudly if the derivation stops finding them or a fourth appears.
runner_gates=$(sed -nE 's/^[[:space:]]*(run_gate[[:space:]]+)?"([^"]+)"[[:space:]]+(shell_lib_tests|mutation_suites_run|bash tools\/onboarding-factory\/scripts\/smoke-test\.sh)([[:space:]].*)?$/\2/p' \
  tools/preflight.sh | sort | tr '\n' '|')
if [[ "$runner_gates" == "recording-rig smoke test|tools/lib mutation suites|tools/lib shell-lib tests|" ]]; then
  pass "preflight.sh runs a shell-lib runner in exactly: $runner_gates"
else
  fail "the gates running a shell-lib runner read '$runner_gates', not the three this lock was written for: update it"
fi
for g in "tools/lib shell-lib tests" "tools/lib mutation suites" "recording-rig smoke test"; do
  if awk -F '\t' -v g="$g" '$1 == "gate" && $5 == g && $6 == "covered"' "$LIST" | grep -q .; then
    fail "a host covers '$g', which runs a shell-lib runner whose self-skips a CACHED record cannot carry"
  else
    pass "no host covers '$g'"
  fi
done

if [[ "$rc" -eq 0 ]]; then echo "local-preflight_test: ALL PASS"; else echo "local-preflight_test: FAILURES" >&2; fi
exit "$rc"
