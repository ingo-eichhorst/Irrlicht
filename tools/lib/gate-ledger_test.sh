#!/usr/bin/env bash
# gate-ledger_test.sh — hold tools/preflight.sh's pass ledger (#2238) to its
# contract: a gate whose exact inputs already passed reports CACHED, and
# nothing else ever does.
#
#   1. units: tools/lib/gate-ledger.sh against a scratch repository — what the
#      input hash covers, exact-key lookup, and that an unreadable or
#      malformed ledger is never a hit and never rewritten;
#   2. the per-suite input derivation, on THIS repository (read-only);
#   3. completeness: every gate preflight.sh runs is answered by
#      tools/lib/gate-inputs.sh, and no declared set leaves out a file the
#      gate's own --changed trigger matches;
#   4. end to end: a copy of the real preflight.sh and its libraries in a
#      sandbox repository, every gate stubbed to append to a call log. The
#      assertions read the call log (did the gate run?) and the summary row,
#      not just the word CACHED.
#
# A check this change ADDS, so its red is proven by committed mutations:
# tools/lib/gate-ledger-mutations_test.sh.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to $REPO_ROOT" >&2; exit 1; }

fails=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; fails=$((fails + 1)); }
indent() { sed 's/^/      | /'; }
has() { grep -qF -- "$1" <<<"$2"; }

for tool in git go awk; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: gate-ledger_test — $tool not found" >&2; exit 1; }
done

TMP=$(mktemp -d "${TMPDIR:-/tmp}/gate-ledger-test.XXXXXX") || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'chmod -R u+rwx "${TMP:?}" 2>/dev/null; rm -rf "${TMP:?}"' EXIT
unset PREFLIGHT_LEDGER

# shellcheck source=gate-ledger.sh
. "$DIR/gate-ledger.sh"
# shellcheck source=gate-inputs.sh
. "$DIR/gate-inputs.sh"

new_repo() {
  mkdir -p "$1" && (
    cd "$1" && git init -q . && git config user.email t@t && git config user.name t &&
      git config commit.gpgsign false
  )
}

# ===========================================================================
echo "== 1. units: gate-ledger.sh on a scratch repository =="
R="$TMP/unit"
new_repo "$R"
mkdir -p "$R/a" "$R/b"
printf 'one\n' >"$R/a/x.txt"
printf 'two\n' >"$R/b/y.txt"
printf '.build/\nignored.txt\n' >"$R/.gitignore"
(cd "$R" && git add -A && git commit -qm base)

gate_ledger_open "$R" "" && [[ "$GATE_LEDGER_STATE" == on ]] \
  && pass "open: on, ledger at <root>/.build/preflight-ledger.tsv" \
  || fail "open did not reach state on (state=$GATE_LEDGER_STATE)"
[[ "$GATE_LEDGER_FILE" == "$(cd "$R" && pwd -P)/.build/preflight-ledger.tsv" ]] \
  && pass "default ledger path" || fail "ledger path is $GATE_LEDGER_FILE"

hash_a() { local t; t=$(gate_ledger_snapshot) && gate_ledger_input_hash "$t" a; }
h0=$(hash_a)
[[ ${#h0} -ge 40 ]] && pass "input hash over a/ is a digest" || fail "no digest for a/ (got '$h0')"
printf 'other\n' >"$R/b/y.txt"
[[ "$(hash_a)" == "$h0" ]] && pass "editing a file outside the set leaves the hash alone" \
  || fail "editing b/y.txt changed the hash of a/"
printf 'ignored\n' >"$R/a/ignored.txt"
[[ "$(hash_a)" == "$h0" ]] && pass "an ignored file inside the set leaves the hash alone" \
  || fail "an ignored file changed the hash"
printf 'one!\n' >"$R/a/x.txt"
h1=$(hash_a)
[[ "$h1" != "$h0" ]] && pass "an uncommitted edit inside the set changes the hash" \
  || fail "an uncommitted edit to a/x.txt did not change the hash"
printf 'new\n' >"$R/a/new.txt"
[[ "$(hash_a)" != "$h1" ]] && pass "a new untracked file inside the set changes the hash" \
  || fail "a new untracked file in a/ did not change the hash"
rm -f "$R/a/new.txt"
[[ "$(hash_a)" == "$h1" ]] && pass "removing it restores the hash" || fail "the hash did not come back"
t=$(gate_ledger_snapshot)
out=$(gate_ledger_input_hash "$t" a no/such/path 2>&1); st=$?
[[ "$st" == 1 ]] && has "no/such/path" "$out" \
  && pass "a declared path with no entry fails the hash (exit 1), naming it" \
  || { fail "a declared path with no entry did not fail the hash (exit $st)"; echo "$out" | indent; }
[[ "$(gate_ledger_input_hash "$t" ./a/ a)" == "$(gate_ledger_input_hash "$t" a)" ]] \
  && pass "./a/ and a are the same declaration" || fail "./a/ and a hash differently"

gate_ledger_toolchain go || fail "toolchain digest failed"
tc=$GATE_LEDGER_TOOLCHAIN
L=$GATE_LEDGER_FILE
when=$(gate_ledger_lookup "gate X" full any "$h1" "$tc"); st=$?
[[ "$st" == 1 && ! -e "$L" ]] && pass "no ledger yet: a miss" || fail "lookup with no ledger answered $st"
gate_ledger_record "gate X" full any "$h1" "$tc" && pass "record a pass" || fail "record failed"
when=$(gate_ledger_lookup "gate X" full any "$h1" "$tc"); st=$?
[[ "$st" == 0 && "$when" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T ]] && pass "the same key hits, with its timestamp" \
  || fail "the recorded key missed (exit $st, '$when')"
for probe in "gate|full|any|$h1|$tc" "gate X|changed:abc|any|$h1|$tc" "gate X|full|strict|$h1|$tc" \
             "gate X|full|any|$h0|$tc" "gate X|full|any|$h1|$h0"; do
  IFS='|' read -r p_id p_scope p_strict p_in p_tc <<<"$probe"
  if gate_ledger_lookup "$p_id" "$p_scope" "$p_strict" "$p_in" "$p_tc" >/dev/null; then
    fail "a key differing in one field hit: $p_id/$p_scope/$p_strict"
  fi
done
pass "a key differing in any one field (id prefix, scope, strictness, input, toolchain) misses"
gate_ledger_record "gate X" full any "$h0" "$tc"
[[ $(grep -c $'^gate X\t' "$L") == 1 ]] && pass "a new pass replaces the old record for the same id" \
  || fail "the ledger holds $(grep -c $'^gate X\t' "$L") records for one id"
ls "${L%/*}"/.preflight-ledger.?????? >/dev/null 2>&1 && fail "a temp file was left beside the ledger" \
  || pass "no temp file is left beside the ledger"

cp "$L" "$TMP/good-ledger"
printf 'garbage line\n' >>"$L"
before=$(cat "$L")
out=$(gate_ledger_lookup "gate X" full any "$h0" "$tc" 2>&1); st=$?
[[ "$st" == 2 ]] && has "malformed" "$out" \
  && pass "a malformed line distrusts the whole ledger: exit 2, said loudly, no hit" \
  || { fail "a malformed ledger answered $st"; echo "$out" | indent; }
out=$(gate_ledger_record "gate Y" full any "$h0" "$tc" 2>&1); st=$?
[[ "$st" == 2 && "$(cat "$L")" == "$before" ]] \
  && pass "...and is not rewritten by a record" || fail "a malformed ledger was rewritten (exit $st)"
cp "$TMP/good-ledger" "$L"
if [[ "$(id -u)" != 0 ]]; then
  chmod 000 "$L"
  out=$(gate_ledger_lookup "gate X" full any "$h0" "$tc" 2>&1); st=$?
  [[ "$st" == 2 ]] && has "cannot read the ledger" "$out" \
    && pass "an unreadable ledger: exit 2, said loudly, no hit" \
    || { fail "an unreadable ledger answered $st"; echo "$out" | indent; }
  out=$(gate_ledger_record "gate Y" full any "$h0" "$tc" 2>&1); st=$?
  chmod 600 "$L"
  [[ "$st" == 2 && "$(cat "$L")" == "$(cat "$TMP/good-ledger")" ]] \
    && pass "...and is not replaced by a record" || fail "an unreadable ledger was replaced (exit $st)"
fi
out=$(gate_ledger_record $'bad\tid' full any "$h0" "$tc" 2>&1); st=$?
[[ "$st" == 2 ]] && pass "a key that would write a malformed line is refused" || fail "a tab in the id was recorded"
# A suite naming an ignored directory as a Go pattern (`./.build/`, as
# opencode-v2-rig-mutations_test.sh does) must not lose its bounded set:
# `go list` fails on a directory with no Go files, and that failure used to
# key the whole suite on the whole tree.
mkdir -p "$R/.build/x" "$R/tools/lib"
printf 'ls ./.build/x
cat a/x.txt
' >"$R/tools/lib/z-mutations_test.sh"
out=$(gate_ledger_suite_inputs tools/lib/z-mutations_test.sh 2>&1); st=$?
[[ "$st" == 0 ]] && grep -qxF a/x.txt <<<"$out" && ! grep -q '^\.build' <<<"$out" \
  && pass "a Go pattern naming an ignored directory is dropped, not fatal to the set" \
  || { fail "a suite naming ./.build/ lost its bounded set (exit $st)"; echo "$out" | indent; }
rm -rf "$R/tools"
gate_ledger_close

gate_ledger_open "$R" off
gate_ledger_lookup "gate X" full any "$h0" "$tc" >/dev/null; st=$?
gate_ledger_record "gate Z" full any "$h0" "$tc" 2>/dev/null
[[ "$GATE_LEDGER_STATE" == off && "$st" == 1 ]] && ! grep -q '^gate Z' "$L" \
  && pass "PREFLIGHT_LEDGER=off: no lookup hit and nothing written" || fail "off still read or wrote the ledger"
out=$(gate_ledger_open "$TMP" "" 2>&1); st=$?
[[ "$st" == 2 ]] && has "not a git work tree" "$out" \
  && pass "outside a git work tree: broken, said loudly" || fail "open outside a repo answered $st"

# ===========================================================================
echo "== 2. the per-suite input derivation, on this repository =="
gate_ledger_open "$REPO_ROOT" off
GATE_LEDGER_ROOT=$(cd "$REPO_ROOT" && pwd -P)
set_of() { gate_ledger_suite_inputs "tools/lib/$1" 2>/dev/null; }
in_set() { grep -qxF -- "$2" <<<"$1"; }
S=$(set_of quotainherit-account-equality-mutations_test.sh); st=$?
[[ "$st" == 0 ]] || fail "the quotainherit suite did not derive (exit $st)"
in_set "$S" core/application/services/quotainherit.go && pass "a Go row: the file it mutates" \
  || fail "the quotainherit suite's set lacks the file it mutates"
in_set "$S" core/application/services && pass "a Go row: the package it tests" \
  || fail "the quotainherit suite's set lacks its package"
# The suite names neither; only `go list -test -deps` reaches them.
grep -q 'core/domain' tools/lib/quotainherit-account-equality-mutations_test.sh \
  && fail "precondition: the suite now names core/domain itself, so this no longer proves the -deps edge"
in_set "$S" core/domain/session && pass "a Go row: a package it reaches only through go list -deps" \
  || fail "the quotainherit suite's set lacks core/domain/session, a -deps edge"
for want in go.work core/go.mod replaydata tools/mutate.sh tools/lib/shell-lib-suite.sh; do
  in_set "$S" "$want" || fail "the quotainherit suite's set lacks $want"
done
pass "a Go row: go.work, its module, the Go test reads and the harness"
S=$(set_of quotachiplayout-mutations_test.sh)
in_set "$S" platforms/macos && pass "a Swift row: all of platforms/macos" \
  || fail "the quotachiplayout suite's set lacks platforms/macos"
# A derived set must hash as it stands. gate_ledger_suite_key falls back to
# the whole tree when it does not, which is safe and therefore silent — so a
# derivation that names a path the tree has no entry for, or a directory
# together with a file inside it, would otherwise never be noticed.
gate_ledger_open "$REPO_ROOT" "$TMP/derive-ledger.tsv"
t=$(gate_ledger_snapshot)
for s in quotainherit-account-equality-mutations_test.sh quotachiplayout-mutations_test.sh vibe3-column-mutations_test.sh; do
  # shellcheck disable=SC2046  # one path per line, none with whitespace
  out=$(IFS=$'\n'; gate_ledger_input_hash "$t" $(set_of "$s") 2>&1) \
    || { fail "$s: its derived set does not hash"; echo "$out" | indent; }
done
pass "each derived set hashes as it stands, nested paths included"
gate_ledger_close
gate_ledger_open "$REPO_ROOT" off
# shellcheck disable=SC2034  # read by the sourced gate-ledger.sh
GATE_LEDGER_ROOT=$(cd "$REPO_ROOT" && pwd -P)
out=$(gate_ledger_suite_inputs tools/lib/gate-budget_test.sh 2>&1); st=$?
[[ "$st" == 3 ]] && pass "a non-mutation file: exit 3 (keyed on the whole tree)" || fail "a non-mutation file answered $st"
out=$(gate_ledger_suite_inputs tools/lib/preflight-swift-no-xctest-mutations_test.sh 2>&1); st=$?
[[ "$st" == 3 && -z "$(grep -v '^gate-ledger:' <<<"$out")" ]] \
  && pass "a suite reaching a whole-repository scan: exit 3, nothing printed" \
  || { fail "a suite reaching preflight.sh answered $st"; echo "$out" | indent; }

# ===========================================================================
echo "== 3. every gate preflight runs is declared, and no trigger outruns its set =="
# Name<TAB>trigger-regex<TAB>command for every gate call in preflight.sh.
# Continuation lines are joined first; a name or regex that is a variable is
# resolved for the one gate that uses one (SWIFT_GATE_RE).
swift_re=$(sed -n "s/^ *SWIFT_GATE_RE='\(.*\)'$/\1/p" tools/preflight.sh)
[[ -n "$swift_re" ]] || fail "could not read SWIFT_GATE_RE off preflight.sh"
GATES=$(awk '
  { line = $0 }
  /\\$/ { buf = buf substr(line, 1, length(line) - 1); next }
  { line = buf line; buf = "" }
  line ~ /^[[:space:]]*(run_gate|run_gate_scoped|fixture_gate)[[:space:]]/ {
    sub(/^[[:space:]]*/, "", line)
    kw = line; sub(/[[:space:]].*/, "", kw); rest = substr(line, length(kw) + 1)
    re = ""
    if (kw != "run_gate") {
      sub(/^[[:space:]]*/, "", rest)
      if (substr(rest, 1, 1) == "\047") { re = substr(rest, 2); re = substr(re, 1, index(re, "\047") - 1); rest = substr(rest, length(re) + 3) }
      else { re = rest; sub(/[[:space:]].*/, "", re); rest = substr(rest, length(re) + 1) }
    }
    sub(/^[[:space:]]*/, "", rest)
    if (substr(rest, 1, 1) != "\"") next
    name = substr(rest, 2); name = substr(name, 1, index(name, "\"") - 1)
    if (name ~ /^\$/) next
    cmd = substr(rest, length(name) + 3); sub(/^[[:space:]]*/, "", cmd)
    print name "\t" re "\t" cmd
  }' tools/preflight.sh)
n_gates=$(grep -c . <<<"$GATES")
[[ "$n_gates" -ge 25 ]] && pass "read $n_gates gate calls off preflight.sh" \
  || { fail "read only $n_gates gate calls off preflight.sh — the parser is stale"; echo "$GATES" | indent; }
TRACKED=$(git ls-files)
covered() { # <path> <declared-set> — the path is inside one declared path
  local p
  while IFS= read -r p; do
    [[ -n "$p" ]] || continue
    [[ "$p" == . || "$1" == "$p" || "$1" == "$p"/* ]] && return 0
  done <<<"$2"
  return 1
}
undeclared="" outrun="" compared=0 badtc=""
while IFS=$'\t' read -r name re cmd; do
  [[ -n "$name" ]] || continue
  [[ "$re" == '"$SWIFT_GATE_RE"' ]] && re=$swift_re
  [[ "$name" == "macOS Swift build" ]] && re=$swift_re
  rc=0; gate_inputs "$name" || rc=$?
  set_paths=""
  case "$rc" in
    0)
      set_paths=$GATE_INPUT_PATHS
      # shellcheck disable=SC2086  # a list of toolchain names
      gate_ledger_toolchain $GATE_INPUT_TOOLS 2>/dev/null || badtc="$badtc [$name: $GATE_INPUT_TOOLS]" ;;
    1) continue ;;
    *)
      read -r c1 c2 c3 <<<"$cmd"
      if [[ "$c1" == bash && "$c2" == tools/lib/*_test.sh && -z "${c3:-}" ]]; then
        set_paths=$(gate_ledger_suite_inputs "$c2" 2>/dev/null) || set_paths=.
      else
        undeclared="$undeclared [$name]"
        continue
      fi ;;
  esac
  [[ -n "$re" ]] || continue
  compared=$((compared + 1))
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    covered "$f" "$set_paths" || outrun="$outrun [$name: $f]"
  done < <(grep -E -- "$re" <<<"$TRACKED")
done <<<"$GATES"
[[ -z "$badtc" ]] && pass "every declared toolchain name computes a digest" \
  || fail "declared toolchains that cannot be computed, so the gate never caches:$badtc"
[[ -z "$undeclared" ]] && pass "every gate has a row in gate-inputs.sh, a reason to always run, or is one tools/lib file" \
  || fail "gates with no input set and no reason to always run:$undeclared"
# A floor, so a parser that stops reading triggers cannot pass by comparing
# nothing: 24 cached gates carry a trigger regex at #2238 (the count this
# check printed then).
[[ "$compared" -ge 18 ]] && pass "compared the trigger of $compared cached gates against their sets" \
  || fail "compared only $compared triggers against input sets — the parser is stale"
[[ -z "$outrun" ]] && pass "no gate's --changed trigger matches a tracked file its input set leaves out" \
  || fail "a trigger matches files the input set leaves out:$outrun"

# ===========================================================================
echo "== 4. end to end: a sandboxed preflight with every gate stubbed =="
SB="$TMP/sb"; BIN="$TMP/bin"; CALLS="$TMP/calls.log"
new_repo "$SB"
mkdir -p "$SB/tools/lib" "$BIN" "$SB/core" "$SB/replaydata" "$SB/platforms/web" "$SB/platforms/herdr" \
  "$SB/docs" "$SB/tools/onboarding-factory/desktop-helper" "$SB/tools/onboarding-factory/scripts" \
  "$SB/tools/elfdans-drive" "$SB/tools/seed-autonomy-spans" "$SB/tools/autonomy-backfill"
cp tools/preflight.sh "$SB/tools/" &&
  cp tools/lib/gate-budget.sh tools/lib/shell-lib-suite.sh tools/lib/gate-ledger.sh tools/lib/gate-inputs.sh \
     tools/lib/gate-ledger-scan.awk tools/lib/gate-ledger-tokens.awk \
     tools/lib/changed-files.sh tools/lib/swift-suite.sh "$SB/tools/lib/" \
  || { echo "FAIL: could not build the sandbox" >&2; exit 1; }
# One stub for every gate command the tested groups run: append its name and
# arguments to the call log, then honour STUB_RC / STUB_SLEEP / STUB_TOUCH.
stub() {
  cat >"$1" <<STUB
#!/usr/bin/env bash
echo "$2 \$*" >>"\$STUB_CALLS"
if [[ -n "\${STUB_TOUCH:-}" ]]; then echo touched >>"\$STUB_TOUCH"; fi
if [[ -n "\${STUB_SLEEP:-}" ]]; then sleep "\$STUB_SLEEP"; fi
exit "\${STUB_RC:-0}"
STUB
  chmod +x "$1"
}
stub "$SB/tools/ars-gate.sh" ars
stub "$SB/tools/state-vocabulary-lint.sh" svl
stub "$SB/tools/replay-fixtures.sh" replay
stub "$SB/tools/onboarding-factory/desktop-helper/test.sh" desktop
stub "$SB/tools/onboarding-factory/scripts/smoke-test.sh" smoke
cat >"$BIN/go" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  version) echo "go version stub"; exit 0 ;;
  list) exit 0 ;;
esac
echo "go $*" >>"$STUB_CALLS"
if [[ -n "${STUB_SLEEP:-}" ]]; then sleep "$STUB_SLEEP"; fi
exit "${STUB_RC:-0}"
STUB
chmod +x "$BIN/go"
printf 'package core\n' >"$SB/core/x.go"
printf 'module irrlicht/core\n' >"$SB/core/go.mod"
for f in replaydata/r.txt platforms/web/w.js platforms/herdr/h.txt tools/build-release.sh go.work go.work.sum \
         version.json docs/readme.md tools/elfdans-drive/x tools/seed-autonomy-spans/x tools/autonomy-backfill/x; do
  printf 'x\n' >"$SB/$f"
done
# The tools gate's corpus: a plain file, a mutation suite, and one that skips
# itself. Each logs its run.
cat >"$SB/tools/lib/a_test.sh" <<'T'
echo "file a" >>"$STUB_CALLS"; exit 0
T
cat >"$SB/tools/lib/b-mutations_test.sh" <<'T'
# a mutation suite: on a dirty tree it exits 0 unless CI or MUTATION_FIXTURES_STRICT is set
echo "file b" >>"$STUB_CALLS"; exit 0
T
cat >"$SB/tools/lib/c-mutations_test.sh" <<'T'
echo "file c" >>"$STUB_CALLS"; echo "cannot run here" >"$SHELL_LIB_SUITE_SKIP_NOTE"; exit 77
T
printf '.build/\n' >"$SB/.gitignore"
(cd "$SB" && git add -A && git commit -qm base && git update-ref refs/remotes/origin/main HEAD) \
  || { echo "FAIL: could not commit the sandbox" >&2; exit 1; }

# pf <out-var-suffix> <args...> — run the sandboxed preflight, lax, with the
# stubs first on PATH; leaves its output in OUT and status in ST, and the call
# log it produced in RAN.
pf() {
  : >"$CALLS"
  OUT=$(cd "$SB" && env -u CI -u MUTATION_FIXTURES_STRICT -u PREFLIGHT_LEDGER PATH="$BIN:$PATH" \
          STUB_CALLS="$CALLS" HERDR_SESSION=qa-none BUDGET_TERM_GRACE_SECONDS=1 \
          ${PF_ENV[@]+"${PF_ENV[@]}"} bash tools/preflight.sh "$@" 2>&1)
  ST=$?
  RAN=$(cat "$CALLS")
}
PF_ENV=()
row() { # <gate name> — the result column of that gate's summary row
  awk -v name="$1" '
    /^  summary$/ { insum = 1; next }
    insum {
      line = $0; sub(/^  /, "", line)
      if (index(line, name) == 1) {
        rest = substr(line, length(name) + 1)
        if (rest ~ /^ +[A-Z][A-Z ]*$/) { gsub(/^ +| +$/, "", rest); print rest }
      }
    }' <<<"$OUT"
}
LEDGER="$SB/.build/preflight-ledger.tsv"

echo "-- 4a. two runs on an unchanged tree --"
pf --only arch
[[ "$ST" == 0 && "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "first run: the ARS gate ran and passed" || { fail "first run did not run the gate (exit $ST)"; echo "$OUT" | tail -20 | indent; }
pf --only arch
[[ "$ST" == 0 && "$(row "ARS architecture gate")" == CACHED ]] && ! has "ars " "$RAN" \
  && pass "second run: CACHED, and the stub was not called" || { fail "second run was not CACHED (exit $ST)"; echo "$OUT" | tail -20 | indent; }
grep -qE 'ARS architecture gate  — CACHED [0-9a-f]{12} \(passed [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z\)$' <<<"$OUT" \
  && pass "the banner reads CACHED <hash> (passed <timestamp>)" || fail "no 'CACHED <hash> (passed <timestamp>)' banner"
has "1 gate(s) CACHED" "$OUT" && pass "the closing tally names the cached gate count" || fail "no closing CACHED tally"

echo "-- 4b. a change inside the declared set runs the gate; one outside does not --"
printf 'package core // edited\n' >"$SB/core/x.go"
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "editing core/x.go (declared) re-runs the gate" || { fail "editing a declared input left the gate CACHED"; echo "$OUT" | tail -12 | indent; }
printf 'prose edit\n' >>"$SB/docs/readme.md"
pf --only arch
[[ "$(row "ARS architecture gate")" == CACHED ]] && ! has "ars " "$RAN" \
  && pass "editing docs/readme.md (not declared) leaves it CACHED" || fail "an undeclared file invalidated the gate"

echo "-- 4c. --no-cache runs it, and still records --"
pf --only arch --no-cache
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" && has "cache: --no-cache" "$OUT" \
  && pass "--no-cache: the gate ran" || fail "--no-cache did not run the gate"
printf 'package core // edited again\n' >"$SB/core/x.go"
pf --only arch --no-cache
pf --only arch
[[ "$(row "ARS architecture gate")" == CACHED ]] && pass "...and a --no-cache pass is recorded" \
  || fail "a --no-cache pass was not recorded"

echo "-- 4d. PREFLIGHT_LEDGER=off: nothing read, nothing written --"
mv "$LEDGER" "$TMP/sb-ledger"
PF_ENV=(PREFLIGHT_LEDGER=off)
pf --only arch; pf --only arch
PF_ENV=()
[[ "$(row "ARS architecture gate")" == PASS && ! -e "$LEDGER" ]] && has "ars " "$RAN" \
  && pass "off: the gate runs every time and no ledger appears" || fail "off still cached or wrote a ledger"
mv "$TMP/sb-ledger" "$LEDGER"

echo "-- 4e. an unreadable ledger is never a hit --"
pf --only arch
[[ "$(row "ARS architecture gate")" == CACHED ]] || fail "precondition: the gate should be CACHED before the ledger is broken"
if [[ "$(id -u)" != 0 ]]; then
  chmod 000 "$LEDGER"
  pf --only arch
  chmod 600 "$LEDGER"
  [[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" && has "cannot read the ledger" "$OUT" \
    && pass "mode 000: the gate ran, and the run said why" \
    || { fail "an unreadable ledger did not make the gate run loudly"; echo "$OUT" | tail -12 | indent; }
fi

echo "-- 4f. a malformed ledger is never a hit --"
pf --only arch
[[ "$(row "ARS architecture gate")" == CACHED ]] || fail "precondition: CACHED before the ledger is corrupted"
cp "$LEDGER" "$TMP/sb-ledger"
printf 'a torn line\n' >>"$LEDGER"
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" && has "malformed" "$OUT" \
  && pass "a malformed line beside a matching record: the gate ran, and the run said why" \
  || { fail "a malformed ledger still produced CACHED"; echo "$OUT" | tail -12 | indent; }
cp "$TMP/sb-ledger" "$LEDGER"

echo "-- 4g. a FAIL and a TIMEOUT are never recorded --"
printf 'package core // fail case\n' >"$SB/core/x.go"
PF_ENV=(STUB_RC=1); pf --only arch; PF_ENV=()
[[ "$(row "ARS architecture gate")" == FAIL ]] || fail "precondition: the stub should FAIL"
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "after a FAIL the gate runs again" || fail "a FAIL was recorded as a pass"
printf 'package core // timeout case\n' >"$SB/core/x.go"
PF_ENV=(STUB_SLEEP=6); pf --only arch --budget 2; PF_ENV=()
[[ "$(row "ARS architecture gate")" == TIMEOUT ]] || { fail "precondition: the stub should TIMEOUT"; echo "$OUT" | tail -8 | indent; }
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "after a TIMEOUT the gate runs again" || fail "a TIMEOUT was recorded as a pass"

echo "-- 4h. a gate whose inputs change while it runs is not recorded --"
# The stub appends to a declared input while it runs; putting the file back
# afterwards restores the inputs the gate STARTED from, so a pass recorded
# under that starting key would now read CACHED for a tree it never saw whole.
printf 'package core // touch case\n' >"$SB/core/x.go"
PF_ENV=(STUB_TOUCH="$SB/core/x.go"); pf --only arch; PF_ENV=()
[[ "$(row "ARS architecture gate")" == PASS ]] || { fail "precondition: the touching stub should PASS"; echo "$OUT" | tail -8 | indent; }
has "inputs changed while it ran" "$OUT" && pass "the run says the pass was not recorded, and why" \
  || fail "no 'inputs changed while it ran' line"
printf 'package core // touch case\n' >"$SB/core/x.go"
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "a pass over inputs that changed under it is not recorded" || fail "a pass over moving inputs was recorded"

echo "-- 4i. a --changed pass never answers an unscoped run; an unscoped pass answers both --"
printf 'package core // scope case\n' >"$SB/core/x.go"
pf --only go --changed
[[ "$(row "core module tests")" == PASS ]] && grep -q '^go test irrlicht/core' <<<"$RAN" \
  || { fail "precondition: --changed should run the scoped core tests"; echo "$OUT" | tail -15 | indent; }
pf --only go
[[ "$(row "core module tests")" == PASS ]] && grep -q '^go test ./core/\.\.\.' <<<"$RAN" \
  && pass "after a --changed pass, the unscoped run still runs the core tests" \
  || { fail "a --changed pass answered an unscoped run"; echo "$OUT" | tail -15 | indent; }
pf --only go --changed
[[ "$(row "core module tests")" == CACHED ]] && ! grep -q '^go test' <<<"$RAN" \
  && pass "the unscoped pass answers the next --changed run" || fail "an unscoped pass did not answer a --changed run"

echo "-- 4j. lock: every declared gate in the go group is CACHED on an unchanged tree --"
pf --only go
pf --only go
bad=""
while IFS= read -r g; do
  [[ -n "$g" ]] || continue
  r=$(row "$g")
  if gate_inputs "$g"; then [[ "$r" == CACHED ]] || bad="$bad [$g=$r]"; else [[ "$r" == PASS ]] || bad="$bad [$g=$r]"; fi
done < <(awk '/^  summary$/ {s = 1; getline; next} s && /^$/ {exit} s && /^  [^ ]/ { sub(/^  /, ""); sub(/  +[A-Z][A-Z ]*$/, ""); print }' <<<"$OUT")
[[ -z "$bad" && "$ST" == 0 ]] && pass "second go run: every declared gate CACHED, gofmt (always runs) PASS" \
  || { fail "second go run:$bad (exit $ST)"; echo "$OUT" | tail -25 | indent; }

echo "-- 4k. the ledger is asked before the budget: CACHED needs no time, a gate that must run is NOT RUN --"
# Everything is recorded (4j). An edit to core/ invalidates every gate that
# declares core; the Desktop helper declares only its own directory. The first
# core gate outlives the budget, so the run is out of time before the rest.
printf 'package core // budget case\n' >"$SB/core/x.go"
PF_ENV=(STUB_SLEEP=6); pf --only go --budget 2; PF_ENV=()
[[ "$(row "go vet (core)")" == TIMEOUT && "$(row "core module tests")" == "NOT RUN" ]] \
  || { fail "precondition: go vet (core) should TIMEOUT and core module tests be NOT RUN"; echo "$OUT" | tail -20 | indent; }
[[ "$(row "Claude Desktop helper tests")" == CACHED ]] && ! has "desktop" "$RAN" \
  && pass "a cached gate behind an exhausted budget reads CACHED, not NOT RUN" \
  || { fail "a cached gate behind an exhausted budget read '$(row "Claude Desktop helper tests")'"; echo "$OUT" | tail -20 | indent; }
[[ "$ST" != 0 ]] && pass "...and the run still fails for the gates that did not finish" || fail "an exhausted budget exited 0"

echo "-- 4l. tools/lib files: recorded only from a strict run, never a self-skip --"
(cd "$SB" && git add -A && git commit -qm state) >/dev/null
pf --only tools
pf --only tools
[[ "$(grep -c '^file [ab]' <<<"$RAN")" == 2 ]] && ! has "CACHED" "$(grep '^== tools/lib' <<<"$OUT")" \
  && pass "lax: a and b run on the second run too — nothing was recorded" \
  || { fail "a lax run recorded a tools/lib pass"; echo "$OUT" | grep -E '^== |shell-lib-suite' | indent; }
PF_ENV=(MUTATION_FIXTURES_STRICT=1); pf --only tools; pf --only tools; PF_ENV=()
[[ "$ST" == 0 ]] && ! grep -q '^file [ab]' <<<"$RAN" && grep -q '^file c' <<<"$RAN" \
  && pass "strict: a and b CACHED on the second run, c (skips itself) ran again" \
  || { fail "strict: a/b were not cached or c was (exit $ST)"; echo "$RAN" | indent; echo "$OUT" | grep -E '^== |shell-lib-suite' | indent; }
grep -qE '^== tools/lib/b-mutations_test.sh == CACHED [0-9a-f]{12} \(passed ' <<<"$OUT" \
  && pass "the file line reads CACHED <hash> (passed <timestamp>)" || fail "no CACHED line for b-mutations_test.sh"
has "cached 2" "$OUT" && pass "the census counts the cached files" || fail "the census has no cached column"
[[ "$(row "tools/lib shell-lib tests")" == PASS && "$(row "tools/lib fixtures that skipped themselves")" == SKIP ]] \
  && pass "the suite row is PASS and the self-skip row still prints" \
  || { fail "suite row '$(row "tools/lib shell-lib tests")', self-skip row '$(row "tools/lib fixtures that skipped themselves")'"; }
grep -q 'c-mutations_test.sh' "$LEDGER" && fail "a self-skip was recorded in the ledger" \
  || pass "the self-skipping file has no record"
pf --only tools
! grep -q '^file [ab]' <<<"$RAN" && pass "a lax run may use strict records" || fail "a lax run ignored strict records"

echo
if [[ "$fails" -eq 0 ]]; then
  echo "gate-ledger_test: ALL PASS"
else
  echo "gate-ledger_test: $fails FAILED" >&2
  exit 1
fi
