#!/usr/bin/env bash
# local-preflight-verify_test.sh — hold tools/lib/local-preflight-verify.sh
# (#2264) to its contract: which macOS jobs a `local-preflight` status covers.
#
#   judge   every rule in the verifier's header, one case each, against a
#           throwaway list and hand-built statuses: a valid status covers the
#           jobs its host covers in full and no other; a creator other than
#           the host's login, a failure state, a stale hash, a wrong format
#           version, a missing status, unreadable statuses, a missing or
#           malformed list, a fork, an untrusted author and a job with no rows
#           each give "not covered" with a named reason. go-test is not
#           covered when the host's `tools/lib mutation suites` row is
#           excluded or missing (#2237), on a throwaway list and on the real
#           one with every other go-test row covered. The newest status
#           wins. On a push, a landed tree that is not the attested tree is
#           not covered.
#   decide  against a stubbed `gh` that logs every call and serves files: the
#           poll waits for a status that arrives late and stops at its
#           deadline for one that never does (bounded by this file's own
#           watchdog); a failed GET is not covered even when the failed call
#           printed a valid answer; a job no host covers in full is decided at
#           once, with no call, and so is go-test with no mutation-suites
#           row; a push finds the merged PR and compares trees;
#           and the output file gets exactly one `<job>=<verdict>` line per job.
#
# Every check here is one #2264 adds, so its red is proven by committed
# mutations: tools/lib/local-preflight-verify-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }
V="$REPO_ROOT/tools/lib/local-preflight-verify.sh"
[[ -f "$V" ]] || { echo "FAIL: $V not found" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: local-preflight-verify_test — $1 not found" >&2; exit 1; }; }
need jq
need git

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; rc=1; }

TMP=$(mktemp -d -t lpv-test) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT

# The base list: host factory covers go-test's three rows (the mutation suites'
# among them) and swift-build, and not swift-test; host mac covers nothing.
LIST="$TMP/list.tsv"
printf '%s\n' \
  '# a throwaway list' \
  'format	v1' \
  'host	factory	not-ingo' \
  'host	mac	ingo-eichhorst' \
  'gate	factory	test.yml/go-test/Lint skill files	skills	skill-file lint	covered	probed' \
  'gate	factory	test.yml/go-test/gofmt check	go	gofmt	covered	probed' \
  'gate	factory	test.yml/go-test/Test the shared shell libs/mutation suites	tools	tools/lib mutation suites	covered	probed' \
  'gate	factory	macos-swift.yml/swift-build	swift	macOS Swift build	covered	probed' \
  'gate	factory	macos-swift.yml/swift-test	swift	macOS Swift build + test	excluded	no XCTest' \
  'gate	mac	test.yml/go-test/Lint skill files	skills	skill-file lint	excluded	not probed' >"$LIST"
HASH=$(shasum -a 256 <"$LIST" | cut -c1-12)
SHA=0123456789abcdef0123456789abcdef01234567
REPO=owner/repo

# status <state> <creator> <description> <created_at> <id> — one status object.
status() {
  jq -n --arg s "$1" --arg c "$2" --arg d "$3" --arg t "$4" --argjson i "$5" \
    '{context: "local-preflight", state: $s, creator: {login: $c}, description: $d, created_at: $t, id: $i}'
}
GOOD_DESC="v1 host=factory covered=$HASH gates=4"
# statuses <file> <object>... — a statuses answer (newest first, as GitHub
# returns it) with an unrelated context mixed in.
statuses() {
  local f="$1"
  shift
  { printf '%s\n' "$@"; printf '%s\n' '{"context":"ci/other","state":"success","creator":{"login":"x"},"description":"","created_at":"2026-12-21T00:00:00Z","id":1}'; } | jq -s . >"$f"
}

# judge [args...] — run judge with the defaults below overridden by args;
# leaves OUT (stdout), ST.
judge() {
  OUT=$("$BASH" "$V" judge --list "$LIST" --statuses "$TMP/st.json" --sha "$SHA" \
    --author not-ingo --head-repo "$REPO" --base-repo "$REPO" "$@" 2>"$TMP/judge.err")
  ST=$?
}
verdict() { awk -F '\t' -v j="$1" '$1 == j { print $2; exit }' <<<"$OUT"; }
why() { awk -F '\t' -v j="$1" '$1 == j { print $3; exit }' <<<"$OUT"; }
# expect <label> <job> <verdict> [<reason substring>]
expect() {
  local got w
  got=$(verdict "$2")
  w=$(why "$2")
  if [[ "$got" == "$3" ]] && { [[ -z "${4:-}" ]] || [[ "$w" == *"$4"* ]]; }; then
    pass "$1: $2 $3"
  else
    fail "$1: $2 is '${got:-<no line>}' ($w), want $3${4:+ naming '$4'} (exit $ST)"
  fi
}

echo "== judge =="
statuses "$TMP/st.json" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge
[[ "$ST" == 0 ]] && pass "a valid status: exit 0" || fail "a valid status: exit $ST"
expect "a valid status" go-test covered "by not-ingo (host factory)"
expect "a valid status" swift-build covered
expect "a valid status, an excluded row" swift-test not-covered "does not cover macos-swift.yml/swift-test"

statuses "$TMP/st.json" "$(status success ingo-eichhorst "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge
expect "a creator that is not the named host's login" go-test not-covered "but ingo-eichhorst posted it"

statuses "$TMP/st.json" "$(status failure not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge
expect "a failure state" go-test not-covered "is failure, not success"

statuses "$TMP/st.json" "$(status success not-ingo "v1 host=factory covered=000000000000 gates=4" 2026-12-21T10:00:00Z 5)"
judge
expect "a stale hash" go-test not-covered "stale, or the PR changed the list"

statuses "$TMP/st.json" "$(status success not-ingo "v2 host=factory covered=$HASH gates=4" 2026-12-21T10:00:00Z 5)"
judge
expect "a wrong format version" go-test not-covered "does not match the v1 grammar"

statuses "$TMP/st.json"
judge
[[ "$ST" == 3 ]] && pass "no status: exit 3, so a poll may wait" || fail "no status: exit $ST, want 3"
expect "no status" go-test not-covered "no local-preflight status"

printf 'not json' >"$TMP/st.json"
judge
expect "unreadable statuses" go-test not-covered "could not be read"
echo '{"message":"Not Found"}' >"$TMP/st.json"
judge
expect "statuses that are an object, not an array" go-test not-covered "could not be read"

statuses "$TMP/st.json" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge --list "$TMP/missing.tsv"
expect "a list missing on the base ref" go-test not-covered "covered-gate list is missing"
# A status attesting the malformed list's own hash, so only the list check
# stands between it and "covered".
grep -v '^format' "$LIST" >"$TMP/noformat.tsv"
statuses "$TMP/st.json" "$(status success not-ingo "v1 host=factory covered=$(shasum -a 256 <"$TMP/noformat.tsv" | cut -c1-12) gates=4" 2026-12-21T10:00:00Z 5)"
judge --list "$TMP/noformat.tsv"
expect "a malformed list (no format record)" go-test not-covered "malformed"
statuses "$TMP/st.json" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"

judge --head-repo fork/repo
expect "a fork" go-test not-covered "is not the base repo"
judge --head-repo ""
expect "an unknown head repo" go-test not-covered "is not the base repo"
judge --author 'dependabot[bot]'
expect "an untrusted author" go-test not-covered "dependabot[bot] is not on the allowlist"

# A host with no swift rows at all.
grep -v 'swift' "$LIST" >"$TMP/noswift.tsv"
NHASH=$(shasum -a 256 <"$TMP/noswift.tsv" | cut -c1-12)
statuses "$TMP/st.json" "$(status success not-ingo "v1 host=factory covered=$NHASH gates=3" 2026-12-21T10:00:00Z 5)"
judge --list "$TMP/noswift.tsv"
expect "a job the host has no row for" swift-build not-covered "has no row for macos-swift.yml/swift-build"
expect "the same status, a job it does cover" go-test covered

# go-test and the mutation suites (#2237): a same-repo PR's CI skips them, so
# a go-test covered without their gate would run them nowhere.
# judge_list <list> — judge a valid status attesting <list> itself.
judge_list() {
  statuses "$TMP/st.json" "$(status success not-ingo "v1 host=factory covered=$(shasum -a 256 <"$1" | cut -c1-12) gates=3" 2026-12-21T10:00:00Z 5)"
  judge --list "$1"
}
awk -F '\t' -v OFS='\t' '$2 == "factory" && $5 == "tools/lib mutation suites" { $6 = "excluded" } 1' "$LIST" >"$TMP/mut-excluded.tsv"
awk -F '\t' '!($2 == "factory" && $5 == "tools/lib mutation suites")' "$LIST" >"$TMP/mut-missing.tsv"
judge_list "$TMP/mut-excluded.tsv"
expect "the mutation-suites row excluded" go-test not-covered "does not cover test.yml/go-test/Test the shared shell libs/mutation suites"
expect "the mutation-suites row excluded, another job" swift-build covered
judge_list "$TMP/mut-missing.tsv"
expect "the mutation-suites row missing" go-test not-covered "has no row for the gate tools/lib mutation suites"
expect "the mutation-suites row missing, another job" swift-build covered
# The real list, so a row renamed there cannot leave the rule matching
# nothing: with every factory go-test row covered go-test is covered, which
# shows the three lists differ in that one row alone.
REAL=tools/lib/local-preflight-covered.tsv
awk -F '\t' -v OFS='\t' '$1 == "gate" && $2 == "factory" && index($3, "test.yml/go-test/") == 1 { $6 = "covered" } 1' "$REAL" >"$TMP/real-all.tsv"
judge_list "$TMP/real-all.tsv"
expect "the real list, every go-test row covered" go-test covered
awk -F '\t' -v OFS='\t' '$2 == "factory" && $5 == "tools/lib mutation suites" { $6 = "excluded" } 1' "$TMP/real-all.tsv" >"$TMP/real-excluded.tsv"
judge_list "$TMP/real-excluded.tsv"
expect "the real list, only the mutation-suites row excluded" go-test not-covered "Test the shared shell libs/mutation suites"
awk -F '\t' '!($2 == "factory" && $5 == "tools/lib mutation suites")' "$TMP/real-all.tsv" >"$TMP/real-missing.tsv"
judge_list "$TMP/real-missing.tsv"
expect "the real list, the mutation-suites row missing" go-test not-covered "has no row for the gate tools/lib mutation suites"

statuses "$TMP/st.json" \
  "$(status failure not-ingo "$GOOD_DESC" 2026-12-21T11:00:00Z 9)" \
  "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge
expect "an older success under a newer failure" go-test not-covered "is failure"
statuses "$TMP/st.json" \
  "$(status success not-ingo "$GOOD_DESC" 2026-12-21T11:00:00Z 9)" \
  "$(status failure not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
judge
expect "a newer success over an older failure" go-test covered

judge --landed-tree aaaa --attested-tree bbbb
expect "push: a landed tree that is not the attested tree" go-test not-covered "is not the attested head's tree"
judge --landed-tree aaaa --attested-tree aaaa
expect "push: the landed tree is the attested tree" go-test covered
judge --landed-tree "" --attested-tree ""
expect "push: no trees" go-test not-covered "is not the attested head's tree"

judge --jobs go-test
[[ "$(grep -c . <<<"$OUT")" == 1 && "$(verdict go-test)" == covered ]] &&
  pass "--jobs go-test prints that one job" || fail "--jobs go-test printed: $OUT"

"$BASH" "$V" judge --list "$LIST" --statuses "$TMP/st.json" >/dev/null 2>&1
[[ "$?" == 2 ]] && pass "judge without --sha: usage error, exit 2" || fail "judge without --sha did not exit 2"

echo "== decide (a stubbed gh) =="
BIN="$TMP/bin"
SRV="$TMP/srv"
mkdir -p "$BIN" "$SRV"
GHLOG="$TMP/gh.log"
# The stub serves files from $SRV: statuses.<n> on the n-th statuses call when
# it exists (else statuses), pulls, commit-<sha>. A file with a `.fail`
# twin makes the call print that file and exit 1, as a failed call can.
cat >"$BIN/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GHLOG"
[ "${1:-}" = api ] || exit 9
case "$2" in
  -X* | --method*) echo "stub gh: a write was attempted" >&2; exit 8 ;;
  */statuses*)
    n=$(grep -c '/statuses' "$GHLOG")
    f="$SRV/statuses"; [ -e "$SRV/statuses.$n" ] && f="$SRV/statuses.$n" ;;
  */pulls) f="$SRV/pulls" ;;
  */git/commits/*) f="$SRV/commit-${2##*/}" ;;
  *) exit 7 ;;
esac
if [ -e "$f.fail" ]; then cat "$f"; echo "HTTP 502" >&2; exit 1; fi
[ -e "$f" ] || { echo "HTTP 404" >&2; exit 1; }
cat "$f"
STUB
chmod +x "$BIN/gh"

# decide [args...] — run decide bounded by a watchdog of WATCH seconds (the
# poll's own deadline is what is under test, so it cannot be its own bound).
# Leaves OUT (stdout), ST, GOT (the output file), CALLS (gh calls), TOOK.
WATCH=15
decide() {
  local out="$TMP/decide.out" t0=$SECONDS pid waited=0
  : >"$GHLOG"
  : >"$TMP/ghout"
  (cd "$TMP" && PATH="$BIN:$PATH" GHLOG="$GHLOG" SRV="$SRV" exec "$BASH" "$V" decide --repo "$REPO" \
    --list "$LIST" --output "$TMP/ghout" "$@") >"$out" 2>&1 &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if [[ $((SECONDS - t0)) -ge "$WATCH" ]]; then
      kill "$pid" 2>/dev/null
      waited=1
      break
    fi
    sleep 1
  done
  wait "$pid" 2>/dev/null
  ST=$?
  [[ "$waited" == 1 ]] && ST=watchdog
  TOOK=$((SECONDS - t0))
  OUT=$(cat "$out")
  GOT=$(cat "$TMP/ghout")
  CALLS=$(grep -c . "$GHLOG")
}
PR=(--event pull_request --sha "$SHA" --author not-ingo --head-repo "$REPO")

rm -f "$SRV"/*
statuses "$SRV/statuses.1"
statuses "$SRV/statuses.2"
statuses "$SRV/statuses" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
decide "${PR[@]}" --jobs "go-test" --deadline 6 --interval 1
if [[ "$ST" == 0 && "$GOT" == "go_test=covered" && "$CALLS" == 3 ]] &&
  grep -qF "go-test is covered by not-ingo (host factory)" <<<"$OUT" && grep -qE "Decided after [0-9]+s, 3 poll\(s\)" <<<"$OUT"; then
  pass "a status that arrives on the third poll: covered, after 3 polls, elapsed time named"
else
  fail "a late status: exit $ST, output '$GOT', $CALLS call(s); stdout: $OUT"
fi
grep -q -- '-X\|--method\|POST' "$GHLOG" && fail "decide made a write call: $(cat "$GHLOG")" || pass "every gh call was a GET"

rm -f "$SRV"/*
statuses "$SRV/statuses"
decide "${PR[@]}" --jobs "go-test" --deadline 3 --interval 1
if [[ "$ST" == 0 && "$GOT" == "go_test=not-covered" && "$TOOK" -lt 15 ]] && grep -qF "no local-preflight status" <<<"$OUT"; then
  pass "a status that never arrives: not covered once the 3s deadline passed (took ${TOOK}s)"
else
  fail "a status that never arrives: exit $ST after ${TOOK}s (deadline 3s, watchdog ${WATCH}s), output '$GOT'; stdout: $OUT"
fi

rm -f "$SRV"/*
statuses "$SRV/statuses" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
touch "$SRV/statuses.fail"
decide "${PR[@]}" --jobs "go-test" --deadline 0 --interval 1
if [[ "$ST" == 0 && "$GOT" == "go_test=not-covered" ]] && grep -qF "statuses failed" <<<"$OUT"; then
  pass "a failed GET that printed a valid answer anyway: not covered, the failure named"
else
  fail "a failed GET: exit $ST, output '$GOT'; stdout: $OUT"
fi

rm -f "$SRV"/*
decide "${PR[@]}" --jobs "swift-test" --deadline 6 --interval 1
if [[ "$ST" == 0 && "$GOT" == "swift_test=not-covered" && "$CALLS" == 0 && "$TOOK" -lt 5 ]] &&
  grep -qF "no host in the base ref's covered-gate list covers every gate of it" <<<"$OUT"; then
  pass "a job no host covers in full: decided at once, with no gh call"
else
  fail "an uncoverable job: exit $ST, output '$GOT', $CALLS call(s), ${TOOK}s; stdout: $OUT"
fi

rm -f "$SRV"/*
statuses "$SRV/statuses"
decide "${PR[@]}" --jobs "go-test" --deadline 6 --interval 1 --list "$TMP/mut-missing.tsv"
if [[ "$ST" == 0 && "$GOT" == "go_test=not-covered" && "$CALLS" == 0 && "$TOOK" -lt 5 ]]; then
  pass "go-test on a list with no mutation-suites row: decided at once, with no gh call"
else
  fail "go-test, no mutation-suites row: exit $ST, output '$GOT', $CALLS call(s), ${TOOK}s; stdout: $OUT"
fi

rm -f "$SRV"/*
statuses "$SRV/statuses"
decide --event pull_request --sha "$SHA" --author someone --head-repo "$REPO" --jobs "go-test" --deadline 6 --interval 1
if [[ "$GOT" == "go_test=not-covered" && "$CALLS" == 1 ]] && grep -qF "someone is not on the allowlist" <<<"$OUT"; then
  pass "an untrusted author: decided on the first poll, without waiting"
else
  fail "an untrusted author: output '$GOT', $CALLS call(s); stdout: $OUT"
fi

rm -f "$SRV"/*
statuses "$SRV/statuses" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
decide "${PR[@]}" --jobs "swift-build swift-test" --deadline 0 --interval 1
if [[ "$GOT" == $'swift_build=covered\nswift_test=not-covered' ]]; then
  pass "two jobs: one output line each, keys with underscores"
else
  fail "two jobs: output '$GOT'"
fi

echo "== decide on a push =="
HEAD_SHA=fedcba9876543210fedcba9876543210fedcba98
rm -f "$SRV"/*
jq -n --arg s "$SHA" --arg h "$HEAD_SHA" '[{number: 7, merged_at: "2026-12-21T12:00:00Z", merge_commit_sha: $s,
  user: {login: "not-ingo"}, head: {sha: $h, repo: {full_name: "owner/repo"}}}]' >"$SRV/pulls"
echo '{"tree":{"sha":"tree1"}}' >"$SRV/commit-$SHA"
echo '{"tree":{"sha":"tree1"}}' >"$SRV/commit-$HEAD_SHA"
statuses "$SRV/statuses" "$(status success not-ingo "$GOOD_DESC" 2026-12-21T10:00:00Z 5)"
decide --event push --sha "$SHA" --jobs "go-test" --deadline 300 --interval 1
if [[ "$GOT" == "go_test=covered" ]] && grep -q "commits/$HEAD_SHA/statuses" "$GHLOG"; then
  pass "a push whose tree is the merged PR's attested head: covered, judged on the head"
else
  fail "a push, same tree: output '$GOT'; calls: $(tr '\n' ';' <"$GHLOG"); stdout: $OUT"
fi
echo '{"tree":{"sha":"tree2"}}' >"$SRV/commit-$SHA"
decide --event push --sha "$SHA" --jobs "go-test" --deadline 300 --interval 1
if [[ "$GOT" == "go_test=not-covered" ]] && grep -qF "is not the attested head's tree" <<<"$OUT"; then
  pass "a push whose tree is not the attested head's: not covered"
else
  fail "a push, other tree: output '$GOT'; stdout: $OUT"
fi
echo '[]' >"$SRV/pulls"
decide --event push --sha "$SHA" --jobs "go-test" --deadline 300 --interval 1
if [[ "$GOT" == "go_test=not-covered" ]] && grep -qF "a direct push runs in full" <<<"$OUT"; then
  pass "a push with no merged PR: not covered"
else
  fail "a direct push: output '$GOT'; stdout: $OUT"
fi
touch "$SRV/pulls.fail"
decide --event push --sha "$SHA" --jobs "go-test" --deadline 300 --interval 1
if [[ "$GOT" == "go_test=not-covered" && "$TOOK" -lt 5 ]] && grep -qF "could not be read" <<<"$OUT"; then
  pass "a push whose PR lookup fails: not covered, with no wait"
else
  fail "a failed PR lookup: output '$GOT' after ${TOOK}s; stdout: $OUT"
fi

if [[ "$rc" -eq 0 ]]; then echo "local-preflight-verify_test: ALL PASS"; else echo "local-preflight-verify_test: FAILURES" >&2; fi
exit "$rc"
