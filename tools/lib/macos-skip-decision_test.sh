#!/usr/bin/env bash
# macos-skip-decision_test.sh — the workflow tripwire for #2264: each macOS
# job (test.yml's go-test, macos-swift.yml's swift-build and swift-test) is
# skipped only on a `decide` job that succeeded and said `covered`, and the
# `decide` job judges with the BASE ref's verifier.
#
#   1. every macOS job `needs: decide`, and its `if:`, evaluated with GitHub's
#      job-level semantics for every way `decide` can end, skips only for
#      result success with output `covered`. A failed `decide` runs it, a
#      cancelled workflow runs nothing, a skipped `decide` runs it;
#   2. `decide` runs on a Linux runner for pull_request and push only, maps
#      one output per job, and checks out the base ref (never the PR head)
#      for its verifier;
#   3. its `run:` block, extracted with tools/lib/workflow-step.sh and run
#      under the shell GitHub would use, in a sandbox standing in for the base
#      checkout: with no verifier on the base it writes `not-covered` for
#      every job and says why; with the real verifier, a stubbed `gh` and a
#      valid status, `covered`; for an untrusted author, `not-covered`; on a
#      push, `covered` when the landed tree is the merged PR head's, and
#      `not-covered` when it is not.
#
# The `if:` evaluator models exactly the forms these jobs use: `!cancelled()`,
# the status functions, `needs.decide.result`, `needs.decide.outputs.<key>`,
# quoted strings, `==`, `!=`, `&&`, `||` and parentheses, with GitHub's
# implicit `success() &&` when no status function appears and its
# case-insensitive string comparison. Anything else is a refusal (FAIL), never
# a guess. Every check here is one #2264 adds; its red is proven by committed
# mutations: tools/lib/local-preflight-verify-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: macos-skip-decision_test — $1 not found" >&2; exit 1; }; }
need jq
need awk
need sed
# shellcheck source=workflow-step.sh
. tools/lib/workflow-step.sh || { echo "FAIL: cannot source tools/lib/workflow-step.sh" >&2; exit 1; }

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; rc=1; }

TMP=$(mktemp -d -t macos-skip-decision) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT

STEP="Decide which macOS jobs a local-preflight status covers"
BASE_REF_EXPR="\${{ github.event_name == 'pull_request' && github.event.pull_request.base.sha || github.event.before }}"
# workflow  job  output-key
MACOS_JOBS='.github/workflows/test.yml go-test go_test
.github/workflows/macos-swift.yml swift-build swift_build
.github/workflows/macos-swift.yml swift-test swift_test'

# job_key <workflow> <job> <key> — the value of a job's one-line `<key>:`.
job_key() {
  awk -v j="  $2:" -v k="    $3: " '
    $0 == j { in_job = 1; next }
    in_job && /^  [a-z][a-z0-9_-]*:$/ { exit }
    in_job && index($0, k) == 1 { print substr($0, length(k) + 1); exit }' "$1"
}

# if_eval <expr> <decide-result> <decide-output> <workflow-cancelled: true|false>
# — prints `run` or `skip`; status 2 (and a reason) for a form it does not model.
if_eval() {
  local e="$1" res out j rest
  res=$(printf '%s' "$2" | tr '[:upper:]' '[:lower:]')
  out=$(printf '%s' "$3" | tr '[:upper:]' '[:lower:]')
  e=${e#\$\{\{}
  e=${e%\}\}}
  case "$e" in
    *'success()'* | *'failure()'* | *'cancelled()'* | *'always()'*) ;;
    *) e="success() && ($e)" ;;
  esac
  j=$(printf '%s' "$e" | sed -E \
    -e 's/!cancelled\(\)/($cancelled | not)/g' \
    -e 's/cancelled\(\)/$cancelled/g' \
    -e 's/success\(\)/$success/g' \
    -e 's/failure\(\)/$failure/g' \
    -e 's/always\(\)/true/g' \
    -e 's/needs\.decide\.result/$result/g' \
    -e 's/needs\.decide\.outputs\.[a-z_]+/$output/g' \
    -e "s/'([^']*)'/\"\\1\"/g" \
    -e 's/&&/ and /g' \
    -e 's/[|][|]/ or /g')
  if printf '%s' "$j" | grep -q '![^=]'; then
    echo "a '!' this evaluator does not model in: $1"
    return 2
  fi
  rest=$(printf '%s' "$j" | sed -E -e 's/[$](cancelled|success|failure|result|output)//g' -e 's/"[a-z_-]*"//g' \
    -e 's/(and|or|not|true)//g' -e 's/[()|!= ]//g')
  if [ -n "$rest" ]; then
    echo "a token this evaluator does not model ('$rest') in: $1"
    return 2
  fi
  jq -nr --argjson cancelled "$4" --argjson success "$([ "$res" = success ] && echo true || echo false)" \
    --argjson failure "$([ "$res" = failure ] && echo true || echo false)" \
    --arg result "$res" --arg output "$out" "if ($j) then \"run\" else \"skip\" end" 2>&1 || return 2
}

echo "== 1. every macOS job is skipped only on decide's success with 'covered' =="
while read -r wf job key; do
  needs=$(job_key "$wf" "$job" needs)
  [[ "$needs" == decide ]] && pass "$wf $job needs: decide" || fail "$wf $job: needs is '$needs', not decide"
  cond=$(job_key "$wf" "$job" if)
  if [[ -z "$cond" ]]; then
    fail "$wf $job has no one-line if: — nothing gates it on decide"
    continue
  fi
  [[ "$cond" == *"outputs.$key "* ]] || fail "$wf $job: its if: does not read needs.decide.outputs.$key: $cond"
  # result  output  workflow-cancelled  want  label
  while IFS='|' read -r res out wfc want label; do
    got=$(if_eval "$cond" "$res" "$out" "$wfc")
    st=$?
    if [[ "$st" == 0 && "$got" == "$want" ]]; then
      pass "$wf $job, $label: $want"
    else
      fail "$wf $job, $label: got '$got' (status $st), want $want — if: $cond"
    fi
  done <<'CASES'
success|covered|false|skip|decide succeeded, covered
success|not-covered|false|run|decide succeeded, not-covered
success||false|run|decide succeeded, no output
success|yes|false|run|decide succeeded, another word
failure|covered|false|run|decide failed after writing covered
failure||false|run|decide failed
cancelled|covered|false|run|decide cancelled on its own (its timeout)
skipped||false|run|decide skipped
cancelled||true|skip|the workflow cancelled
CASES
done <<<"$MACOS_JOBS"

echo "== 2. decide: Linux, one output per job, the base ref's verifier =="
for wf in .github/workflows/test.yml .github/workflows/macos-swift.yml; do
  # GitHub's job `if:` for the events these workflows declare: only
  # pull_request and push may run the decision; any other run skips it and
  # every macOS job runs.
  dif=$(job_key "$wf" decide if)
  [[ "$dif" == "github.event_name == 'pull_request' || github.event_name == 'push'" ]] &&
    pass "$wf decide runs for pull_request and push" ||
    fail "$wf decide's if: is '$dif', not pull_request or push"
  ro=$(job_key "$wf" decide runs-on)
  [[ "$ro" == ubuntu-* ]] && pass "$wf decide runs on $ro" || fail "$wf decide runs on '$ro', not a Linux runner"
  ref=$(awk '/^  decide:$/ { d = 1; next } d && /^  [a-z][a-z0-9_-]*:$/ { exit } d && /^          ref: / { sub(/^          ref: /, ""); print; exit }' "$wf")
  [[ "$ref" == "$BASE_REF_EXPR" ]] && pass "$wf decide checks out the base ref" ||
    fail "$wf decide checks out '$ref', not the base ref ($BASE_REF_EXPR)"
  while read -r w job key; do
    [[ "$w" == "$wf" ]] || continue
    grep -qxF "      $key: \${{ steps.verify.outputs.$key }}" "$wf" && pass "$wf decide outputs $key" ||
      fail "$wf decide does not output $key from steps.verify"
  done <<<"$MACOS_JOBS"
done

echo "== 3. decide's run: block, extracted and run =="
LIST_BODY='format	v1
host	factory	not-ingo
gate	factory	test.yml/go-test/Lint skill files	skills	skill-file lint	covered	probed
gate	factory	test.yml/go-test/Test the shared shell libs/mutation suites	tools	tools/lib mutation suites	covered	probed
gate	factory	macos-swift.yml/swift-build	swift	macOS Swift build	covered	probed
gate	factory	macos-swift.yml/swift-test	swift	macOS Swift build + test	covered	probed'
SHA=0123456789abcdef0123456789abcdef01234567
mkdir -p "$TMP/bin"
cat >"$TMP/bin/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GHLOG"
case "${1:-} ${2:-}" in
  "api repos/owner/repo/commits/"*"/statuses"*) cat "$STATUSES"; exit 0 ;;
  "api repos/owner/repo/commits/"*"/pulls") cat "$PULLS"; exit 0 ;;
  "api repos/owner/repo/git/commits/"*) printf '{"tree":{"sha":"%s"}}\n' "$(sed -n "s|^${2##*/} ||p" "$TREES")"; exit 0 ;;
esac
echo "stub gh: unexpected call: $*" >&2
exit 9
STUB
chmod +x "$TMP/bin/gh"

# run_block <workflow> <jobs> <base-dir> <author> [event] [sha] — run the
# extracted body as GitHub would, from <base-dir>. Leaves OUT (stdout+stderr),
# ST, GOT (the GITHUB_OUTPUT file).
run_block() {
  local wf="$1" body="$TMP/body.sh" argv=()
  if ! workflow_step_body "$wf" "$STEP" >"$body"; then
    fail "$wf: could not extract the '$STEP' run: block"
    ST=x OUT="" GOT=""
    return
  fi
  read -r -a argv <<<"$(workflow_step_shell "$wf" "$STEP")" || { fail "$wf: no shell for '$STEP'"; return; }
  : >"$TMP/ghout"
  : >"$TMP/gh.log"
  OUT=$(cd "$3" && env PATH="$TMP/bin:$PATH" GHLOG="$TMP/gh.log" STATUSES="$TMP/statuses.json" \
    PULLS="$TMP/pulls.json" TREES="$TMP/trees" \
    GITHUB_OUTPUT="$TMP/ghout" GH_TOKEN=x EVENT="${5:-pull_request}" REPO=owner/repo BASE_SHA=basesha \
    SHA="${6:-$SHA}" AUTHOR="$4" HEAD_REPO=owner/repo JOBS="$2" "${argv[@]}" "$body" 2>&1)
  ST=$?
  GOT=$(cat "$TMP/ghout")
}

for wfjobs in ".github/workflows/test.yml|go-test|go_test=not-covered|go_test=covered" \
  ".github/workflows/macos-swift.yml|swift-build swift-test|swift_build=not-covered swift_test=not-covered|swift_build=covered swift_test=covered"; do
  IFS='|' read -r wf jobs want_none want_cov <<<"$wfjobs"
  want_none=$(tr ' ' '\n' <<<"$want_none")
  want_cov=$(tr ' ' '\n' <<<"$want_cov")
  jobs_in_wf=$(sed -n 's/^          JOBS: //p' "$wf")
  [[ "$jobs_in_wf" == "$jobs" ]] && pass "$wf decide's JOBS is '$jobs'" || fail "$wf decide's JOBS is '$jobs_in_wf', not '$jobs'"

  rm -rf "$TMP/base"
  mkdir -p "$TMP/base/tools/lib"
  run_block "$wf" "$jobs" "$TMP/base" not-ingo
  if [[ "$ST" == 0 && "$GOT" == "$want_none" ]] && grep -qF "has no tools/lib/local-preflight-verify.sh" <<<"$OUT"; then
    pass "$wf: a base ref with no verifier: every job not-covered, and the notice says why"
  else
    fail "$wf: a base ref with no verifier: exit $ST, output '$GOT'; stdout: $OUT"
  fi

  cp tools/lib/local-preflight-verify.sh tools/lib/local-preflight.sh "$TMP/base/tools/lib/"
  printf '%s\n' "$LIST_BODY" >"$TMP/base/tools/lib/local-preflight-covered.tsv"
  hash=$(shasum -a 256 <"$TMP/base/tools/lib/local-preflight-covered.tsv" | cut -c1-12)
  jq -n --arg d "v1 host=factory covered=$hash gates=4" \
    '[{context: "local-preflight", state: "success", creator: {login: "not-ingo"}, description: $d, created_at: "2026-12-21T10:00:00Z", id: 5}]' \
    >"$TMP/statuses.json"
  run_block "$wf" "$jobs" "$TMP/base" not-ingo
  if [[ "$ST" == 0 && "$GOT" == "$want_cov" ]]; then
    pass "$wf: the base ref's verifier and a valid status: every job covered"
  else
    fail "$wf: a valid status: exit $ST, output '$GOT'; stdout: $OUT"
  fi
  run_block "$wf" "$jobs" "$TMP/base" 'dependabot[bot]'
  if [[ "$ST" == 0 && "$GOT" == "$want_none" ]] && grep -qF "not on the allowlist" <<<"$OUT"; then
    pass "$wf: an untrusted author: every job not-covered"
  else
    fail "$wf: an untrusted author: exit $ST, output '$GOT'; stdout: $OUT"
  fi

  # A push to main: the merge commit's PR is $SHA's, and the status is on
  # $SHA. The run block passes empty AUTHOR and HEAD_REPO, as GitHub does.
  MERGE=fedcba9876543210fedcba9876543210fedcba98
  jq -n --arg m "$MERGE" --arg h "$SHA" \
    '[{merged_at: "2026-12-21T11:00:00Z", merge_commit_sha: $m, user: {login: "not-ingo"}, head: {sha: $h, repo: {full_name: "owner/repo"}}}]' \
    >"$TMP/pulls.json"
  printf '%s tree-a\n%s tree-a\n' "$MERGE" "$SHA" >"$TMP/trees"
  run_block "$wf" "$jobs" "$TMP/base" "" push "$MERGE"
  if [[ "$ST" == 0 && "$GOT" == "$want_cov" ]]; then
    pass "$wf: a push whose tree is the attested PR head's: every job covered"
  else
    fail "$wf: a push, same tree: exit $ST, output '$GOT'; stdout: $OUT"
  fi
  printf '%s tree-b\n%s tree-a\n' "$MERGE" "$SHA" >"$TMP/trees"
  run_block "$wf" "$jobs" "$TMP/base" "" push "$MERGE"
  if [[ "$ST" == 0 && "$GOT" == "$want_none" ]]; then
    pass "$wf: a push whose tree is not the attested one: every job not-covered"
  else
    fail "$wf: a push, another tree: exit $ST, output '$GOT'; stdout: $OUT"
  fi
done

if [[ "$rc" -eq 0 ]]; then echo "macos-skip-decision_test: ALL PASS"; else echo "macos-skip-decision_test: FAILURES" >&2; fi
exit "$rc"
