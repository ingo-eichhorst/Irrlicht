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
# runs no shell-lib runner. `suitehost` covers the shell-lib tests, and
# `mixhost` one gate of each kind section 11 needs.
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
#      suite SKIP and the run fail. A pass an attest run recorded on this
#      exact tree does answer CACHED. A file that failed or changed the tree
#      is not recorded, and a record made on another tree counts for nothing.
#  11. the other direction: a run without --attest answers a gate CACHED from
#      an attest run's pass on this whole tree, and its line says `attested`.
#      It does not once any file changed, with another toolchain, under
#      --no-cache, or (the ARS gate) once origin/main moved. The same holds
#      for a core gate that narrows itself under --changed and for a gate that
#      is one tools/lib file. Neither run writes a plain record for it.
#
# The poster's own preconditions are graded in local-preflight_test.sh. This
# file tests checks the change ADDS, so its red is proven by committed
# mutations: tools/lib/local-preflight-mutations_test.sh and
# tools/lib/local-preflight-verify-mutations_test.sh.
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
GOBIN_STUB="$TMP/gobin"
JQBIN="$TMP/jqbin"
mkdir -p "$SB/tools/lib" "$SB/site" "$SB/platforms/macos" "$BIN" "$SBTMP" "$SWBIN" "$TMP/clt" \
  "$GOBIN_STUB" "$JQBIN" "$SB/core" "$SB/replaydata" "$SB/platforms/web" "$SB/platforms/herdr" ||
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
  'host	mixhost	mix-login' \
  'gate	mixhost	c/core	go	core module tests	covered	probed' \
  'gate	mixhost	c/ars	arch	ARS architecture gate	covered	probed' \
  'gate	mixhost	c/site-tests	site	static-site lint tests	covered	probed' >"$SB/tools/lib/local-preflight-covered.tsv"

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
stub "$SB/tools/third-party-notices.sh" notices
# Two mutation suites, so the uncovered mutation-suite gate has something it
# must not run.
stub "$SB/tools/lib/cli-version-mutations_test.sh" clifix
stub "$SB/tools/lib/drive-daemon-mutations_test.sh" ddfix
printf '<html></html>\n' >"$SB/site/index.html"
printf 'placeholder\n' >"$SB/platforms/macos/README"
# What section 11's core and ARS gates declare as input: a declared path with
# no entry in the tree would leave the gate unkeyed.
stub "$SB/tools/ars-gate.sh" ars
printf 'package core\n' >"$SB/core/x.go"
printf 'module irrlicht/core\n' >"$SB/core/go.mod"
for f in replaydata/r.txt platforms/web/w.js platforms/herdr/h.txt tools/build-release.sh tools/replay-fixtures.sh; do
  printf 'x\n' >"$SB/$f"
done
# go, for section 11 alone: logs what it is asked to test or vet, and passes.
cat >"$GOBIN_STUB/go" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  version) echo "go version stub"; exit 0 ;;
  list | env) exit 0 ;;
esac
echo "go $*" >>"$STUB_CALLS"
STUB
# Another version of one tool the site gates are keyed on.
printf '#!/usr/bin/env bash\necho jq-another-version\n' >"$JQBIN/jq"
chmod +x "$GOBIN_STUB/go" "$JQBIN/jq"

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
if grep -qE '^== tools/lib/site-lint_test\.sh == CACHED ' <<<"$OUT" && [[ "$(row "tools/lib shell-lib tests")" == PASS ]]; then
  pass "two non-attest strict runs: the second answers the file CACHED from its per-file record"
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
pf STUB_LOGIN=suite-login --attest --only tools
grep -qx "sitelinttest strict=1" <<<"$RAN" && pass "a file attested on another tree runs again on this one" ||
  { fail "a file attested on another tree answered for this one: exit $ST, row '$(row "tools/lib shell-lib tests")'"; show; }
# This tree is new, so only that attest run can have recorded the file.
pf --only tools
grep -qE '^== tools/lib/site-lint_test\.sh == CACHED [0-9a-f]{12} \(passed ' <<<"$OUT" && ! grep -q "^sitelinttest" <<<"$RAN" &&
  pass "a run without --attest finds the file's plain record of that attest pass" ||
  { fail "an attest pass of a tools/lib file did not answer a run without --attest"; show; }
ATT_REC="attest:tools/lib/site-lint_test.sh"
# has_record <id>: the ledger holds a record under exactly this id.
has_record() { grep -qxF -- "$1" <<<"$(cut -f1 "$LEDGER" 2>/dev/null)"; }
has_record "$ATT_REC" || fail "10: the attest run left no $ATT_REC record, so the absences below prove nothing"
rm -f "$LEDGER"
pf STUB_LOGIN=suite-login STUB_RC=1 --attest --only tools
[[ "$ST" != 0 && "$(row "tools/lib shell-lib tests")" == FAIL ]] && ! has_record "$ATT_REC" &&
  pass "a file that fails is not recorded for the attestation" ||
  { fail "a failing file was recorded, or passed: exit $ST, row '$(row "tools/lib shell-lib tests")'"; show; }
rm -f "$LEDGER"
pf STUB_LOGIN=suite-login STUB_TOUCH="$SB/left-behind.txt" --attest --only tools
[[ "$ST" != 0 ]] && grep -q "^sitelinttest" <<<"$RAN" && ! has_record "$ATT_REC" &&
  pass "a file that changes the tree while it runs is not recorded" ||
  { fail "a file that changed the tree was recorded for the attestation (exit $ST)"; show; }
rm -f "$SB/left-behind.txt" "$LEDGER"
pf STUB_LOGIN=suite-login STUB_SKIP77=1 --attest --only tools
if [[ "$ST" != 0 && "$(row "tools/lib shell-lib tests")" == SKIP ]] && grep -qF "SKIPPED ITSELF: cannot run on this host" <<<"$OUT"; then
  pass "a file that skips itself inside the covered suite: the suite reads SKIP and the run fails"
else
  fail "a file skipped itself inside the covered suite, and the suite read '$(row "tools/lib shell-lib tests")' (exit $ST)"
  show
fi

echo "== 11. a run without --attest answers from an attest run's pass on this whole tree =="
# forget_plain — drop every record a run without --attest wrote, so that only
# an attest record can answer the next run.
forget_plain() {
  awk -F '\t' '/^#/ || $1 ~ /^attest:/' "$LEDGER" >"$LEDGER.new" && mv "$LEDGER.new" "$LEDGER"
}
# lint_ran: the static-site lint command ran in the last pf, and its row is PASS.
lint_ran() { grep -q '^sitelint ' <<<"$RAN" && [[ "$(row "static-site lint")" == PASS ]]; }
rm -f "$LEDGER"
commit_push eleven.txt one
pf --attest --only site
lint_ran || { fail "11: precondition: the attest run did not run static-site lint"; show; }
pf --changed --only site
if [[ "$ST" == 0 && "$(row "static-site lint")" == CACHED ]] && ! grep -q '^sitelint ' <<<"$RAN"; then
  pass "a --changed run on the attested tree answers the gate CACHED"
else
  fail "an attest pass did not answer a later --changed run on the same tree: static-site lint '$(row "static-site lint")' (exit $ST)"
  show
fi
grep -qE '^  static-site lint  — CACHED [0-9a-f]{12} \(attested [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z\)$' <<<"$OUT" &&
  pass "its line says the pass came from an attest run" || { fail "no 'CACHED <hash> (attested <timestamp>)' line"; show; }
has_record "attest:static-site lint" && ! has_record "static-site lint" &&
  pass "neither run wrote a record under the gate's plain id" ||
  fail "11: ledger ids are $(cut -f1 "$LEDGER" 2>/dev/null | tr '\n' ';'), want attest:static-site lint and no plain static-site lint"
pf --changed --no-cache --only site
lint_ran && pass "--no-cache: the gate runs" || { fail "--no-cache answered a gate from an attest record"; show; }
forget_plain
pf "PATH=$JQBIN:$BIN:$PATH" --changed --only site
lint_ran && pass "another toolchain: the gate runs" ||
  { fail "an attest pass made with another toolchain answered a --changed run"; show; }
forget_plain
# Outside site/, all that static-site lint declares, and not committed: HEAD's
# tree is still the attested one, and what is on disk is not.
echo edited >"$SB/eleven.txt"
pf --changed --only site
lint_ran && pass "an uncommitted edit to a file the gate does not declare: the gate runs" ||
  { fail "an attest pass on another tree answered a --changed run"; show; }
forget_plain
echo one >"$SB/eleven.txt"
pf --changed --only site
[[ "$(row "static-site lint")" == CACHED ]] && pass "the edit undone, the attest pass answers again" ||
  { fail "11: the attest record stopped answering, so the three runs above prove nothing"; show; }

# The core gate narrows itself to the changed packages under --changed, the
# ARS gate is keyed on origin/main too, and static-site lint tests is keyed as
# the tools/lib file it runs.
commit_push core/x.go "package core // eleven"
base=$(git -C "$SB" rev-parse refs/remotes/origin/main)
pf "PATH=$GOBIN_STUB:$BIN:$PATH" STUB_LOGIN=mix-login --attest
[[ "$ST" == 0 ]] && grep -qxF "go test ./core/... -race -count=1" <<<"$RAN" && grep -q '^ars ' <<<"$RAN" && grep -q '^sitelinttest ' <<<"$RAN" ||
  { fail "11: precondition: mixhost's attest run did not run its three gates: exit $ST, calls '$(tr '\n' ';' <<<"$RAN")'"; show; }
pf "PATH=$GOBIN_STUB:$BIN:$PATH" --changed --only go
if [[ "$(row "core module tests")" == CACHED ]] && grep -q '^go vet irrlicht/core' <<<"$RAN" && ! grep -q '^go test' <<<"$RAN"; then
  pass "core module tests, narrowed under --changed: answered by the attested full run"
else
  fail "the attested core module tests did not answer the narrowed --changed run: '$(row "core module tests")', calls '$(tr '\n' ';' <<<"$RAN")'"
  show
fi
# The same go on PATH as the attest run's: it is part of a tools/lib file's
# toolchain.
pf "PATH=$GOBIN_STUB:$BIN:$PATH" --only site
[[ "$(row "static-site lint tests")" == CACHED ]] && ! grep -q '^sitelinttest' <<<"$RAN" &&
  pass "a gate that is one tools/lib file: answered, in a run without --changed too" ||
  { fail "the attested one-file gate did not answer: '$(row "static-site lint tests")'"; show; }
pf "PATH=$GOBIN_STUB:$BIN:$PATH" --changed --only arch
[[ "$(row "ARS architecture gate")" == CACHED ]] && ! grep -q '^ars ' <<<"$RAN" &&
  pass "the ARS gate: answered while origin/main is where it was" ||
  { fail "the attested ARS gate did not answer: '$(row "ARS architecture gate")'"; show; }
git -C "$SB" update-ref refs/remotes/origin/main HEAD~1
pf "PATH=$GOBIN_STUB:$BIN:$PATH" --changed --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && grep -q '^ars ' <<<"$RAN" &&
  pass "the ARS gate: runs once origin/main moved" ||
  { fail "an ARS pass against another origin/main answered: '$(row "ARS architecture gate")'"; show; }
git -C "$SB" update-ref refs/remotes/origin/main "$base"

if [[ "$rc" -eq 0 ]]; then echo "preflight-attest_test: ALL PASS"; else echo "preflight-attest_test: FAILURES" >&2; fi
exit "$rc"
