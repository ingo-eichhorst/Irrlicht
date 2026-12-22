#!/usr/bin/env bash
# preflight-attest_test.sh — hold tools/preflight.sh's attest mode (#2239) to
# its wiring, end to end: the real preflight.sh and its libraries, copied into
# a sandbox repository with a local bare remote, every gate command stubbed,
# and a stubbed `gh` that logs every call.
#
# The sandbox's covered-gate list gives host `sbhost` two covered gates in two
# groups (`skill-file lint`, run every time; `static-site lint`, which the
# ledger can answer CACHED) and one excluded gate beside them, and host
# `toolhost` the tools group's state-vocabulary lint, the one tools gate that
# runs no shell-lib runner. `suitehost` and `muthost` cover the two that do.
# What it pins:
#
#   1. a chunk (`--attest --only <group>`) runs only covered gates, strict,
#      posts nothing, and records its passes in the ledger;
#   2. `--attest --post` posts exactly one status once every covered gate is
#      PASS or CACHED; its summary holds the covered rows and nothing else, and
#      no group the host covers nothing in is entered;
#   3. refusals before any gate runs: --changed, a dirty tree, a malformed
#      list, `gh api user` failing, an unmapped login, a host that covers
#      nothing, a group the host does not cover, --post without --attest;
#   4. refusals after: a gate that dirties the tree, a gate that moves HEAD, a
#      gate that fails, a file that skips itself inside a covered gate, an
#      unpushed HEAD;
#   5. a gate a file skipped itself inside is not recorded as a pass, so the
#      next run runs it again rather than answering CACHED;
#   6. the tools group, entered for a covered gate, neither crashes, nor
#      drops the self-skip log the gates after its runner gates report
#      through, nor plans, runs or gives a row to the uncovered mutation-suite
#      gate (#2237), under --budget too;
#   7. no attest temp file outlives a run, even one that exits early;
#   8. the swift group's own SKIP rows (no XCTest, not macOS) appear only for
#      a gate the host covers (uname, xcode-select, xcrun and swift stubbed);
#   9. (#2264) an attest run answers CACHED only from a pass an attest run
#      recorded on this whole tree: never from a record with another id (a
#      non-attest run's), nor from one whose gate's own inputs are unchanged
#      while the rest of the tree moved;
#  10. (#2264) host `suitehost` covers the tools/lib suite itself: an attest
#      run answers no file CACHED from a per-file record a non-attest strict
#      run made, and a file that skips itself inside the suite makes the
#      suite SKIP and the run fail;
#      In both this and 11, a pass an attest run recorded on this exact tree
#      does answer CACHED;
#  11. (#2237) host `muthost` covers the mutation-suite gate: the same rules
#      hold for it. `--attest --chunk k/n` runs and records a slice and posts
#      nothing; the posting run posts only once every suite has an attested
#      pass on this tree, and then starts none. A suite that failed, skipped
#      itself or changed the tree is not recorded. Under --budget a gate with
#      a suite missing is NOT RUN, whatever other runs recorded. A suite this
#      host cannot run (XCTest) makes the gate SKIP with nothing started and
#      nothing posted.
#
# The poster's own preconditions are graded in local-preflight_test.sh. This
# file tests checks the change ADDS, so its red is proven by committed
# mutations: tools/lib/local-preflight-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; rc=1; }
indent() { sed 's/^/      | /'; }

TMP=$(mktemp -d -t preflight-attest) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
SB="$TMP/sb"
BIN="$TMP/bin"
CALLS="$TMP/calls.log"
SBTMP="$TMP/tmpdir"
SWBIN="$TMP/swiftbin"
mkdir -p "$SB/tools/lib" "$SB/site" "$SB/platforms/macos" "$BIN" "$SBTMP" "$SWBIN" "$TMP/clt" ||
  { echo "FAIL: mkdir" >&2; exit 1; }

# The real preflight.sh and every library it sources, as they are on disk now:
# a mutation fixture edits them in place, and this sandbox must test that edit.
cp tools/preflight.sh "$SB/tools/" &&
  cp tools/lib/gate-budget.sh tools/lib/shell-lib-suite.sh tools/lib/gate-ledger.sh tools/lib/gate-inputs.sh \
    tools/lib/gate-ledger-scan.awk tools/lib/gate-ledger-tokens.awk tools/lib/changed-files.sh \
    tools/lib/swift-suite.sh tools/lib/local-preflight.sh tools/lib/mutation-scope.sh "$SB/tools/lib/" ||
  { echo "FAIL: could not build the sandbox" >&2; exit 1; }

printf '%s\n' \
  'format	v1' \
  'host	sbhost	sb-login' \
  'host	idle	idle-login' \
  'gate	sbhost	c/lint	skills	skill-file lint	covered	probed' \
  'gate	sbhost	c/site	site	static-site lint	covered	probed' \
  'gate	sbhost	c/site-tests	site	static-site lint tests	excluded	not probed' \
  'gate	idle	c/lint	skills	skill-file lint	excluded	not probed' \
  'host	toolhost	tool-login' \
  'gate	toolhost	c/svl	tools	state-vocabulary lint (incomplete state enumerations)	covered	probed' \
  'host	swifthost	swift-login' \
  'gate	swifthost	c/swift	swift	macOS Swift build	covered	probed' \
  'host	suitehost	suite-login' \
  'gate	suitehost	c/suite	tools	tools/lib shell-lib tests	covered	probed' \
  'host	muthost	mut-login' \
  'gate	muthost	c/mut	tools	tools/lib mutation suites	covered	probed' >"$SB/tools/lib/local-preflight-covered.tsv"

# stub <path> <label> — a gate command: logs `<label> strict=<value>`, then
# honours STUB_RC, STUB_TOUCH (creates that file: dirties the tree),
# STUB_COMMIT (makes an empty commit: moves HEAD), STUB_SELF_SKIP (appends a
# self-skip line where the shell-lib runner would) and STUB_SKIP77 (skips
# itself as a test file the runner runs does: a note, then exit 77).
stub() {
  cat >"$1" <<STUB
#!/usr/bin/env bash
echo "$2 strict=\${MUTATION_FIXTURES_STRICT:-unset}" >>"\$STUB_CALLS"
if [[ -n "\${STUB_TOUCH:-}" ]]; then echo touched >"\$STUB_TOUCH"; fi
if [[ -n "\${STUB_COMMIT:-}" ]]; then git commit -q --allow-empty -m moved; fi
if [[ -n "\${STUB_SELF_SKIP:-}" && -n "\${SHELL_LIB_SUITE_SKIP_LOG:-}" ]]; then
  printf 'x-mutations_test.sh\tcannot run here\n' >>"\$SHELL_LIB_SUITE_SKIP_LOG"
fi
if [[ -n "\${STUB_SKIP77:-}" && -n "\${SHELL_LIB_SUITE_SKIP_NOTE:-}" ]]; then
  echo "cannot run on this host" >"\$SHELL_LIB_SUITE_SKIP_NOTE"
  exit 77
fi
exit "\${STUB_RC:-0}"
STUB
  chmod +x "$1"
}
stub "$SB/tools/skill-lint.sh" skilllint
stub "$SB/tools/site-lint.sh" sitelint
stub "$SB/tools/lib/site-lint_test.sh" sitelinttest
stub "$SB/tools/state-vocabulary-lint.sh" svl
# Two mutation suites, so the uncovered mutation-suite gate has something it
# must not run.
stub "$SB/tools/lib/cli-version-mutations_test.sh" clifix
stub "$SB/tools/lib/drive-daemon-mutations_test.sh" ddfix
printf '<html></html>\n' >"$SB/site/index.html"
printf 'placeholder\n' >"$SB/platforms/macos/README"

# The swift group's host seams, as preflight-swift-no-xctest_test.sh stubs
# them: uname -s answers STUB_UNAME (Darwin by default); xcode-select names a
# real directory with no XCTest and xcrun resolves no platform, so the probe
# answers `absent`; swift logs its call and passes a build.
cat >"$SWBIN/uname" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" == "-s" ]]; then echo "${STUB_UNAME:-Darwin}"; exit 0; fi
exec /usr/bin/uname "$@"
STUB
cat >"$SWBIN/xcode-select" <<'STUB'
#!/usr/bin/env bash
echo "$STUB_DEV"
STUB
cat >"$SWBIN/xcrun" <<'STUB'
#!/usr/bin/env bash
exit 1
STUB
cat >"$SWBIN/swift" <<'STUB'
#!/usr/bin/env bash
echo "swift $*" >>"$STUB_CALLS"
if [[ "${1:-}" == "build" ]]; then exit 0; fi
exit 97
STUB
chmod +x "$SWBIN"/*
printf '.build/\n' >"$SB/.gitignore"

cat >"$BIN/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_GH_LOG"
if [ "${1:-}" = api ] && [ "${2:-}" = user ]; then
  [ -n "${STUB_LOGIN:-}" ] || exit 1
  printf '%s\n' "$STUB_LOGIN"
  exit 0
fi
if [ "${1:-}" = api ] && [ "${2:-}" = -X ] && [ "${3:-}" = POST ]; then
  printf '%s\n' "$*" >>"$STUB_GH_POSTS"
  echo "posted: stub"
  exit 0
fi
exit 3
STUB
chmod +x "$BIN/gh"

git -c init.defaultBranch=main init -q --bare "$TMP/remote.git" &&
  git -c init.defaultBranch=feat/x init -q "$SB" &&
  git -C "$SB" config user.email t@example.invalid &&
  git -C "$SB" config user.name t &&
  git -C "$SB" config commit.gpgsign false &&
  git -C "$SB" add -A && git -C "$SB" commit -qm base &&
  git -C "$SB" update-ref refs/remotes/origin/main HEAD &&
  git -C "$SB" remote add origin "$TMP/remote.git" &&
  git -C "$SB" push -q -u origin feat/x 2>/dev/null ||
  { echo "FAIL: could not commit and push the sandbox" >&2; exit 1; }

N=0
# pf [NAME=VALUE ...] <preflight args> — run the sandboxed preflight with the
# stubs first on PATH, lax unless it makes itself strict, under the bash that
# runs this file (so a run under bash 5 tests preflight.sh under bash 5), with
# TMPDIR in the sandbox. Leaves OUT, ST, RAN (the gate call log) and NPOSTS.
pf() {
  local e=() posts
  while [[ "${1-}" =~ ^[A-Z_][A-Z0-9_]*= ]]; do e+=("$1"); shift; done
  N=$((N + 1))
  posts="$TMP/posts.$N"
  : >"$CALLS"
  : >"$posts"
  OUT=$(cd "$SB" && env -u CI -u MUTATION_FIXTURES_STRICT -u PREFLIGHT_LEDGER -u SHELL_LIB_SUITE_SKIP_LOG \
    PATH="$BIN:$PATH" STUB_CALLS="$CALLS" STUB_GH_LOG="$TMP/gh.log" STUB_GH_POSTS="$posts" \
    STUB_LOGIN=sb-login HERDR_SESSION=qa-none TMPDIR="$SBTMP" ${e[@]+"${e[@]}"} "$BASH" tools/preflight.sh "$@" 2>&1)
  ST=$?
  RAN=$(cat "$CALLS")
  if [[ -e "$posts" ]]; then NPOSTS=$(grep -c . "$posts"); else NPOSTS=unknown; fi
  POSTS=$(cat "$posts" 2>/dev/null)
}

# summary_rows — the gate names in the closing summary table, one per line.
summary_rows() {
  awk '/^  summary$/ { s = 1; next } s && /^====/ { next } s && /^$/ { if (seen) exit; next }
       s && /^  [^ ].* +(PASS|FAIL|CACHED|SKIP|TIMEOUT|NOT RUN)$/ {
         seen = 1; line = $0; sub(/^  /, "", line); sub(/ +(PASS|FAIL|CACHED|SKIP|TIMEOUT|NOT RUN)$/, "", line); print line }' <<<"$OUT"
}
row() {
  awk -v n="$1" '/^  summary$/ { s = 1; next } s { l = $0; sub(/^  /, "", l)
    if (index(l, n) == 1) { r = substr(l, length(n) + 1); if (r ~ /^ +[A-Z][A-Z ]*$/) { gsub(/^ +| +$/, "", r); print r; exit } } }' <<<"$OUT"
}
show() { indent <<<"$OUT" >&2; }

echo "== 1. a chunk runs only covered gates, strictly, and posts nothing =="
pf --attest --only skills
[[ "$ST" == 0 ]] && pass "--attest --only skills exits 0" || { fail "--attest --only skills exited $ST"; show; }
grep -qx "skilllint strict=1" <<<"$RAN" && pass "skill-file lint ran with MUTATION_FIXTURES_STRICT=1" ||
  { fail "the covered gate did not run strict (MUTATION_FIXTURES_STRICT=1); calls: $(tr '\n' ';' <<<"$RAN")"; show; }
[[ "$NPOSTS" == 0 ]] && pass "a chunk posts nothing" || fail "a chunk posted $NPOSTS status(es)"
grep -qF "Not posted: no --post" <<<"$OUT" && pass "it says it did not post" || fail "no 'Not posted' line"

pf --attest --only site
[[ "$ST" == 0 && "$(row "static-site lint")" == PASS ]] && pass "--attest --only site: static-site lint PASS" ||
  { fail "--attest --only site: exit $ST, static-site lint '$(row "static-site lint")'"; show; }
if grep -q '^sitelinttest' <<<"$RAN" || [[ -n "$(row "static-site lint tests")" ]]; then
  fail "the excluded gate 'static-site lint tests' ran in attest mode"
  show
else
  pass "the excluded gate in the same group did not run and has no row"
fi
grep -qF "(static-site lint tests: not covered on host sbhost" <<<"$OUT" &&
  pass "the excluded gate is named as not covered" || fail "the excluded gate is not named"

echo "== 2. --attest --post posts once, every covered gate PASS or CACHED =="
pf --attest --post
[[ "$ST" == 0 && "$NPOSTS" == 1 ]] && pass "--attest --post exits 0 and posts exactly once" ||
  { fail "--attest --post: exit $ST, $NPOSTS post(s)"; show; }
[[ "$(row "static-site lint")" == CACHED ]] && pass "static-site lint answered CACHED from the chunk run" ||
  { fail "static-site lint is '$(row "static-site lint")', want CACHED"; show; }
[[ "$(row "skill-file lint")" == PASS ]] && pass "skill-file lint ran (PASS)" || fail "skill-file lint is '$(row "skill-file lint")'"
rows=$(summary_rows | sort | tr '\n' '|')
[[ "$rows" == "skill-file lint|static-site lint|" ]] && pass "the summary holds the two covered rows and nothing else" ||
  { fail "summary rows: $rows"; show; }
# run_gate names every gate it is handed and the host does not cover, so a
# group that was entered shows up here even when none of its gates ran.
uncovered=$(sed -n 's/^  (\([^:]*\): not covered on host .*/\1/p' <<<"$OUT" | sort | tr '\n' '|')
[[ "$uncovered" == "static-site lint tests|" ]] &&
  pass "no group the host covers nothing in was entered (only static-site lint tests is named not covered)" ||
  { fail "a group the host covers nothing in was entered; gates named not covered: $uncovered"; show; }
head=$(git -C "$SB" rev-parse HEAD)
grep -qE "^api -X POST repos/\{owner\}/\{repo\}/statuses/$head -f state=success -f context=local-preflight -f description=v1 host=sbhost covered=[0-9a-f]{12} gates=2 " <<<"$POSTS" &&
  pass "the POST names HEAD, success, local-preflight and 'v1 host=sbhost covered=<hash> gates=2'" ||
  { fail "unexpected POST: $POSTS"; show; }

echo "== 3. refusals before any gate runs =="
# expect_refused <label> <needle> — exit 2, no gate ran, nothing posted.
expect_refused() {
  if [[ "$ST" == 2 && -z "$RAN" && "$NPOSTS" == 0 ]] && grep -qF -- "$2" <<<"$OUT"; then
    pass "$1: refused (exit 2) before any gate ran"
  else
    fail "$1: expected exit 2 naming '$2' with no gate run; got exit $ST, calls '$(tr '\n' ';' <<<"$RAN")'"
    show
  fi
}
pf --attest --changed --post
expect_refused "--attest --changed" "--attest refuses --changed"
pf --post
expect_refused "--post without --attest" "needs --attest"
pf --attest --only web
expect_refused "a group the host covers nothing in" "covers no gate in group web"
pf STUB_LOGIN= --attest
expect_refused "gh api user failing" "did not answer"
pf STUB_LOGIN=nobody --attest
expect_refused "an unmapped gh login" "maps to no host"
cp "$SB/tools/lib/local-preflight-covered.tsv" "$TMP/list.good"
printf 'not\ta list\n' >"$SB/tools/lib/local-preflight-covered.tsv"
pf --attest
expect_refused "a malformed list" "is malformed"
cp "$TMP/list.good" "$SB/tools/lib/local-preflight-covered.tsv"
pf STUB_LOGIN=idle-login --attest
expect_refused "a host that covers nothing" "covers no gate"
echo dirt >"$SB/dirt.txt"
pf --attest --post
expect_refused "a dirty tree" "Commit first"
rm -f "$SB/dirt.txt"

echo "== 4. refusals after the gates ran =="
pf STUB_TOUCH="$SB/left-behind.txt" --attest --only skills
if [[ "$ST" != 0 ]] && grep -qF "not clean after the gates ran" <<<"$OUT"; then
  pass "a gate that dirties the tree fails the chunk"
else
  fail "a gate that dirtied the tree: exit $ST"
  show
fi
rm -f "$SB/left-behind.txt"
pf STUB_COMMIT=1 --attest --only skills
if [[ "$ST" != 0 ]] && grep -qF "HEAD moved while the gates ran" <<<"$OUT"; then
  pass "a gate that moves HEAD fails the chunk"
else
  fail "a gate that moved HEAD: exit $ST"
  show
fi
git -C "$SB" reset -q --hard HEAD~1
pf STUB_RC=1 --attest --post
[[ "$ST" != 0 && "$NPOSTS" == 0 ]] && grep -qF "skill-file lint (group skills): FAIL" <<<"$OUT" &&
  pass "a failing covered gate: nothing posted, and the FAIL is named" || { fail "a failing covered gate: exit $ST, $NPOSTS post(s)"; show; }
pf STUB_SELF_SKIP=1 --attest --post
[[ "$ST" != 0 && "$NPOSTS" == 0 ]] && grep -qF "skipped themselves" <<<"$OUT" &&
  pass "a file that skipped itself inside a covered gate: nothing posted" || { fail "a self-skip: exit $ST, $NPOSTS post(s)"; show; }
echo more >"$SB/more.txt"
git -C "$SB" add -A && git -C "$SB" commit -qm more
pf --attest --post
[[ "$ST" != 0 && "$NPOSTS" == 0 ]] && grep -qF "Push it first" <<<"$OUT" &&
  pass "an unpushed HEAD: nothing posted" || { fail "an unpushed HEAD: exit $ST, $NPOSTS post(s)"; show; }
git -C "$SB" push -q origin feat/x 2>/dev/null
pf --attest --post
[[ "$ST" == 0 && "$NPOSTS" == 1 ]] && pass "pushed: posted" || { fail "after the push: exit $ST, $NPOSTS post(s)"; show; }

echo "== 5. a gate a file skipped itself inside is not recorded as a pass =="
# A site change, so static-site lint has inputs no record answers.
echo '<html><p>changed</p></html>' >"$SB/site/index.html"
git -C "$SB" commit -qam site && git -C "$SB" push -q origin feat/x 2>/dev/null
pf STUB_SELF_SKIP=1 --attest --only site
[[ "$ST" != 0 ]] && grep -qF "skipped themselves" <<<"$OUT" && [[ "$(row "static-site lint")" == SKIP ]] &&
  pass "a covered gate a file skipped itself inside reads SKIP, and the chunk fails" ||
  { fail "a self-skip inside static-site lint: exit $ST, row '$(row "static-site lint")'"; show; }
pf --attest --post
if grep -qx "sitelint strict=1" <<<"$RAN" && [[ "$(row "static-site lint")" == PASS ]]; then
  pass "the next run ran it again rather than answering CACHED from the run that skipped"
else
  fail "after a self-skip run, static-site lint is '$(row "static-site lint")' and its command $(grep -q '^sitelint' <<<"$RAN" && echo ran || echo 'did not run'): a self-skip was recorded as a pass"
  show
fi

echo "== 6. the tools group, entered for a covered gate =="
SVL="state-vocabulary lint (incomplete state enumerations)"
pf STUB_LOGIN=tool-login STUB_SELF_SKIP=1 --attest --only tools
if [[ "$ST" != 0 ]] && grep -qx "svl strict=1" <<<"$RAN" && grep -qF "skipped themselves" <<<"$OUT"; then
  pass "a self-skip inside a gate after the shell-lib suite still reaches the attestation"
else
  fail "toolhost, a self-skipping gate after the shell-lib suite: exit $ST, calls '$(tr '\n' ';' <<<"$RAN")', and no 'skipped themselves'"
  show
fi
pf STUB_LOGIN=tool-login --attest --only tools
rows=$(summary_rows | sort | tr '\n' '|')
if [[ "$ST" == 0 && "$(row "$SVL")" == PASS && "$rows" == "$SVL|" ]]; then
  pass "the covered gate runs and PASSes, and the summary holds it and nothing else"
else
  fail "toolhost --attest --only tools: exit $ST, summary rows '$rows'"
  show
fi
if grep -qE '^(clifix|ddfix) ' <<<"$RAN"; then
  fail "the uncovered mutation-suite gate ran its suites: $(tr '\n' ';' <<<"$RAN")"
else
  pass "the uncovered mutation-suite gate ran no suite"
fi
grep -qF "(tools/lib mutation suites: not covered on host toolhost" <<<"$OUT" &&
  pass "the uncovered mutation-suite gate is named as not covered" ||
  { fail "the uncovered mutation-suite gate is not named as not covered"; show; }
# Under --budget the plan would answer a suite with no passing record NOT RUN,
# a row of its own: attest mode must ask before it plans.
pf STUB_LOGIN=tool-login --attest --only tools --budget 300
rows=$(summary_rows | sort | tr '\n' '|')
if [[ "$ST" == 0 && "$rows" == "$SVL|" ]]; then
  pass "--budget: the summary still holds the covered gate and nothing else"
else
  fail "toolhost --attest --only tools --budget: exit $ST, summary rows '$rows'"
  show
fi

echo "== 7. no attest temp file outlives a run =="
pf --attest --budget bogus
[[ "$ST" == 2 ]] || { fail "--attest --budget bogus exited $ST, wanted 2"; show; }
if left=$(compgen -G "$SBTMP/preflight-attest-self-skips.*"); then
  fail "attest self-skip logs left in TMPDIR: $(tr '\n' ' ' <<<"$left")"
else
  pass "no attest self-skip log is left behind, the early exit included"
fi

echo "== 8. the swift group's own SKIP rows, for a host covering only the build =="
pf "PATH=$SWBIN:$BIN:$PATH" STUB_DEV="$TMP/clt" STUB_LOGIN=swift-login --attest --only swift
if [[ "$ST" == 0 && "$(row "macOS Swift build")" == PASS ]] && grep -q '^swift build' <<<"$RAN" &&
  [[ -z "$(row "macOS Swift test")" ]] && grep -qF "(macOS Swift test: not covered on host swifthost" <<<"$OUT"; then
  pass "no XCTest: the build runs, and the uncovered test half is named, with no row"
else
  fail "no XCTest: exit $ST, build '$(row "macOS Swift build")', test row '$(row "macOS Swift test")'"
  show
fi
pf "PATH=$SWBIN:$BIN:$PATH" STUB_UNAME=Linux STUB_LOGIN=swift-login --attest --only swift
if [[ -z "$(row "macOS Swift build + test")" ]] &&
  grep -qF "(macOS Swift build + test: not covered on host swifthost" <<<"$OUT"; then
  pass "not macOS: the uncovered build-and-test gate is named, with no row"
else
  fail "not macOS: exit $ST, build-and-test row '$(row "macOS Swift build + test")'"
  show
fi

echo "== 9. CACHED in attest mode: an attest run's own pass, on this whole tree (#2264) =="
LEDGER="$SB/.build/preflight-ledger.tsv"
# commit_push <file> <text> — a new commit on the sandbox branch, pushed.
commit_push() {
  echo "$2" >"$SB/$1"
  git -C "$SB" add -A && git -C "$SB" commit -qm "$1" && git -C "$SB" push -q origin feat/x 2>/dev/null
}
commit_push nine.txt one
pf --attest --only site
[[ "$ST" == 0 && "$(row "static-site lint")" == PASS ]] && pass "a fresh tree: static-site lint runs and PASSes" ||
  { fail "9: a fresh tree: exit $ST, static-site lint '$(row "static-site lint")'"; show; }
if grep -q "^attest:static-site lint	full	strict	" "$LEDGER" 2>/dev/null; then
  pass "the attest run recorded its pass under the id 'attest:static-site lint'"
else
  fail "9: no 'attest:static-site lint' record in the ledger: $(cut -f1 "$LEDGER" 2>/dev/null | tr '\n' ';')"
fi
# The same record under the gate's plain id: what a non-attest run's record
# would be if it were keyed alike. An attest run must not read it.
awk -F '\t' -v OFS='\t' '$1 == "attest:static-site lint" { $1 = "static-site lint" } 1' "$LEDGER" >"$LEDGER.new" &&
  mv "$LEDGER.new" "$LEDGER"
pf --attest --only site
if grep -qx "sitelint strict=1" <<<"$RAN" && [[ "$(row "static-site lint")" == PASS ]]; then
  pass "a record under another id (a non-attest run's) is not CACHED: the gate ran"
else
  fail "an attest run answered CACHED from a record it did not write: static-site lint '$(row "static-site lint")'"
  show
fi
pf --attest --only site
[[ "$(row "static-site lint")" == CACHED ]] && pass "an attest run's own pass on the same tree answers CACHED" ||
  { fail "9: the attest run's own record did not answer CACHED: '$(row "static-site lint")'"; show; }
# Outside site/, which is all static-site lint declares: its own inputs are
# unchanged, and the tree is not.
commit_push nine.txt two
pf --attest --only site
if grep -qx "sitelint strict=1" <<<"$RAN" && [[ "$(row "static-site lint")" == PASS ]]; then
  pass "a pass on another tree is not CACHED, even with the gate's declared inputs unchanged"
else
  fail "an attest run answered CACHED from a record keyed on the declared paths, not the whole tree: static-site lint '$(row "static-site lint")'"
  show
fi

echo "== 10. the tools/lib suite, covered (#2264) =="
pf MUTATION_FIXTURES_STRICT=1 --only tools
pf MUTATION_FIXTURES_STRICT=1 --only tools
if grep -qE '^== tools/lib/site-lint_test\.sh == CACHED ' <<<"$OUT" &&
  grep -qE '^== tools/lib/cli-version-mutations_test\.sh == CACHED ' <<<"$OUT" &&
  grep -qE '^== tools/lib/drive-daemon-mutations_test\.sh == CACHED ' <<<"$OUT"; then
  pass "two non-attest strict runs: the second answers each file CACHED from its per-file record, in both tools gates"
else
  fail "10: the non-attest strict runs left no per-file record to test against; second run:"
  show
fi
pf STUB_LOGIN=suite-login --attest --only tools
if [[ "$ST" == 0 && "$(row "tools/lib shell-lib tests")" == PASS ]] && grep -qx "sitelinttest strict=1" <<<"$RAN" &&
  ! grep -qE '^== tools/lib/.* == CACHED ' <<<"$OUT"; then
  pass "an attest run answers no file CACHED from a per-file record: every file ran"
else
  fail "an attest run answered a file CACHED from a per-file record (or the suite did not PASS): exit $ST, row '$(row "tools/lib shell-lib tests")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
pf STUB_LOGIN=suite-login --attest --only tools
if [[ "$ST" == 0 && "$(row "tools/lib shell-lib tests")" == PASS ]] && ! grep -q "^sitelinttest" <<<"$RAN" &&
  grep -qE '^== tools/lib/site-lint_test\.sh == CACHED .*\(attested ' <<<"$OUT"; then
  pass "a second attest run on the same tree answers the file from the first one's own record"
else
  fail "10: a second attest run did not answer from the first one's record: calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
pf STUB_LOGIN=suite-login --attest --no-cache --only tools
grep -qx "sitelinttest strict=1" <<<"$RAN" && pass "--no-cache: the attest run runs every file again" ||
  { fail "--attest --no-cache answered a file from a record"; show; }
commit_push ten.txt one
pf STUB_LOGIN=suite-login STUB_SKIP77=1 --attest --only tools
if [[ "$ST" != 0 && "$(row "tools/lib shell-lib tests")" == SKIP ]] && grep -qF "SKIPPED ITSELF: cannot run on this host" <<<"$OUT"; then
  pass "a file that skips itself inside the covered suite: the suite reads SKIP and the run fails"
else
  fail "a file skipped itself inside the covered suite, and the suite read '$(row "tools/lib shell-lib tests")' (exit $ST)"
  show
fi

echo "== 11. the mutation-suite gate, covered (#2237) =="
MUT="tools/lib mutation suites"
ATT="attest:tools/lib"
# has_record <id> — the ledger holds a record under exactly this id.
has_record() { cut -f1 "$LEDGER" 2>/dev/null | grep -qxF -- "$1"; }
# A per-file record for both suites on this tree, from a non-attest run.
rm -f "$LEDGER"
pf MUTATION_FIXTURES_STRICT=1 --only tools
has_record tools/lib/cli-version-mutations_test.sh && has_record tools/lib/drive-daemon-mutations_test.sh ||
  { fail "11: the non-attest run left no per-file records to test against"; show; }
pf STUB_LOGIN=mut-login --attest --only tools --budget 300
if [[ "$ST" != 0 && "$(row "$MUT")" == "NOT RUN" && -z "$RAN" ]] &&
  grep -qx "    tools/preflight.sh --attest --chunk 1/1" <<<"$OUT" && ! grep -qF "git push" <<<"$OUT"; then
  pass "--budget, suites only other runs recorded: NOT RUN, none started, and the --attest --chunk calls are printed"
else
  fail "suites recorded by other runs, under --budget: exit $ST, row '$(row "$MUT")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
pf STUB_LOGIN=mut-login --attest --chunk 1/2
if [[ "$ST" == 0 && "$NPOSTS" == 0 && "$(row "$MUT")" == PASS && "$RAN" == "clifix strict=1" ]] &&
  has_record "$ATT/cli-version-mutations_test.sh"; then
  pass "--attest --chunk 1/2 runs its slice, strict, records it for the attestation and posts nothing"
else
  fail "--attest --chunk 1/2: exit $ST, $NPOSTS post(s), row '$(row "$MUT")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
has_record "attest:$MUT" && fail "a slice left a record for the whole mutation-suite gate" ||
  pass "a slice leaves no record for the whole gate"
pf STUB_LOGIN=mut-login --attest --post --budget 300
if [[ "$ST" != 0 && "$NPOSTS" == 0 && "$(row "$MUT")" == "NOT RUN" && -z "$RAN" ]] &&
  grep -qx "    drive-daemon-mutations_test.sh" <<<"$OUT" && ! grep -qx "    cli-version-mutations_test.sh" <<<"$OUT"; then
  pass "one slice of two: the posting run refuses, posts nothing and names the suite that is missing"
else
  fail "one slice of two attested: exit $ST, $NPOSTS post(s), row '$(row "$MUT")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
pf STUB_LOGIN=mut-login STUB_RC=1 --attest --chunk 2/2
[[ "$ST" != 0 && "$(row "$MUT")" == FAIL ]] && ! has_record "$ATT/drive-daemon-mutations_test.sh" &&
  pass "a suite that fails in a slice is not recorded" || { fail "a failing slice: exit $ST, row '$(row "$MUT")'"; show; }
pf STUB_LOGIN=mut-login STUB_SKIP77=1 --attest --chunk 2/2
[[ "$ST" != 0 && "$(row "$MUT")" == SKIP ]] && ! has_record "$ATT/drive-daemon-mutations_test.sh" &&
  pass "a suite that skips itself in a slice is not recorded" || { fail "a self-skip in a slice was recorded, or passed: exit $ST, row '$(row "$MUT")'"; show; }
pf STUB_LOGIN=mut-login STUB_TOUCH=left-behind.txt --attest --chunk 2/2
[[ "$ST" != 0 ]] && ! has_record "$ATT/drive-daemon-mutations_test.sh" &&
  pass "a suite that changes the tree while it runs is not recorded" || { fail "a suite that changed the tree was recorded for the attestation (exit $ST)"; show; }
rm -f "$SB/left-behind.txt"
pf STUB_LOGIN=mut-login --attest --chunk 2/2
pf STUB_LOGIN=mut-login --attest --post --budget 300
if [[ "$ST" == 0 && "$NPOSTS" == 1 && "$(row "$MUT")" == PASS && -z "$RAN" ]] && grep -qF "host=muthost" <<<"$POSTS"; then
  pass "both slices attested: the posting run starts no suite, inside a budget, and posts"
else
  fail "both slices attested, then --attest --post: exit $ST, $NPOSTS post(s), row '$(row "$MUT")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
commit_push eleven-a.txt one
pf STUB_LOGIN=mut-login --attest --post --budget 300
[[ "$ST" != 0 && "$NPOSTS" == 0 && "$(row "$MUT")" == "NOT RUN" && -z "$RAN" ]] &&
  pass "slices attested on another tree count for nothing" ||
  { fail "slices attested on another tree answered for this one: exit $ST, $NPOSTS post(s), row '$(row "$MUT")'"; show; }
pf STUB_LOGIN=mut-login --attest --post
if [[ "$ST" == 0 && "$NPOSTS" == 1 ]] && grep -qx "clifix strict=1" <<<"$RAN" && grep -qx "ddfix strict=1" <<<"$RAN"; then
  pass "--attest --post with no slices and no budget: every suite ran in the posting run, and it posted"
else
  fail "muthost --attest --post: exit $ST, $NPOSTS post(s), calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
commit_push eleven-b.txt one
pf STUB_LOGIN=mut-login STUB_SKIP77=1 --attest --post
if [[ "$ST" != 0 && "$NPOSTS" == 0 && "$(row "$MUT")" == SKIP ]] && grep -qF "SKIPPED ITSELF: cannot run on this host" <<<"$OUT"; then
  pass "a mutation suite that skips itself: the gate reads SKIP and nothing is posted"
else
  fail "a mutation suite skipped itself: exit $ST, row '$(row "$MUT")', $NPOSTS post(s)"
  show
fi
# A suite that calls swift_mutation_skip_without_xctest, on a host whose probe
# answers `absent`. printf, not a heredoc: a line of this file starting with
# the call would read as one to swift-fixture-xctest-skip_test.sh's scan.
skip_fn=swift_mutation_skip_without_xctest
stub "$SB/tools/lib/swift-x-mutations_test.sh" swiftfix
printf 'if false; then\n  %s x\nfi\n' "$skip_fn" >>"$SB/tools/lib/swift-x-mutations_test.sh"
commit_push eleven.txt one
pf "PATH=$SWBIN:$BIN:$PATH" STUB_DEV="$TMP/clt" STUB_LOGIN=mut-login --attest --post
if [[ "$ST" != 0 && "$NPOSTS" == 0 && "$(row "$MUT")" == SKIP && -z "$RAN" ]] &&
  grep -qF "swift-x-mutations_test.sh == SKIPPED: no XCTest on this host" <<<"$OUT"; then
  pass "an XCTest suite this host cannot run: the gate reads SKIP, no suite was started, nothing is posted"
else
  fail "an XCTest suite this host cannot run: exit $ST, row '$(row "$MUT")', $NPOSTS post(s), calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
pf "PATH=$SWBIN:$BIN:$PATH" STUB_DEV="$TMP/clt" STUB_LOGIN=mut-login --attest --chunk 1/3
[[ "$(row "$MUT")" == SKIP && -z "$RAN" ]] && pass "...and a slice starts nothing there either" ||
  { fail "a slice on a host that cannot run every suite: row '$(row "$MUT")', calls '$(tr '\n' ';' <<<"$RAN")'"; show; }

if [[ "$rc" -eq 0 ]]; then echo "preflight-attest_test: ALL PASS"; else echo "preflight-attest_test: FAILURES" >&2; fi
exit "$rc"
