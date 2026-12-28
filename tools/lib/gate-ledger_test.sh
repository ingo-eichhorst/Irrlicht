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
# tools/lib/gate-ledger-{record,keys,sets,reads}-mutations_test.sh.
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
# ars: a `go install` from a checkout prints `ars version dev` whatever it
# was built from, so the digest follows the binary, not its --version.
mkdir -p "$TMP/arsbin"
printf '#!/bin/sh\necho "ars version dev"\n' >"$TMP/arsbin/ars"
chmod +x "$TMP/arsbin/ars"
unset _GATE_LEDGER_TC_ars _GATE_LEDGER_TC_DIGEST
PATH="$TMP/arsbin:$PATH" gate_ledger_toolchain ars || fail "ars toolchain digest failed"
a1=$GATE_LEDGER_TOOLCHAIN
printf '#!/bin/sh\necho "ars version dev"\n# rebuilt\n' >"$TMP/arsbin/ars"
unset _GATE_LEDGER_TC_ars _GATE_LEDGER_TC_DIGEST
PATH="$TMP/arsbin:$PATH" gate_ledger_toolchain ars || fail "ars toolchain digest failed"
[[ -n "$a1" && "$a1" != "$GATE_LEDGER_TOOLCHAIN" ]] \
  && pass "a rebuilt ars binary with the same --version changes the toolchain digest" \
  || fail "a different ars binary kept the same toolchain digest"
unset _GATE_LEDGER_TC_ars _GATE_LEDGER_TC_DIGEST
# A tool a gate's tests run, or skip themselves without, is in that gate's
# toolchain: core/cmd/irrlichd/ui_release_tree_test.go runs node, and
# tools/onboarding-factory/internal/probe/reap_test.go skips without tmux. An
# absent tool digests as `absent`, so installing it changes the key, and so
# does an upgrade. PATH holds only git and the stub, so neither depends on
# what this host has installed.
mkdir -p "$TMP/tcbin"
ln -s "$(command -v git)" "$TMP/tcbin/git"
gate_tc() { # <gate> — that gate's toolchain digest, under PATH=$TMP/tcbin
  local t
  for t in go node swift jq ars posix shell tmux; do unset "_GATE_LEDGER_TC_$t"; done
  unset _GATE_LEDGER_TC_DIGEST _GATE_LEDGER_TC_ARGS
  gate_inputs "$1" || return 1
  # shellcheck disable=SC2086  # a list of toolchain names
  PATH="$TMP/tcbin" gate_ledger_toolchain $GATE_INPUT_TOOLS
}
for gt in "core module tests|node" "onboarding-factory tests|tmux"; do
  g=${gt%|*} tool=${gt#*|}
  rm -f "$TMP/tcbin/$tool"
  gate_tc "$g" 2>/dev/null; d1=$GATE_LEDGER_TOOLCHAIN
  printf '#!/bin/sh\necho "%s 1.0"\n' "$tool" >"$TMP/tcbin/$tool"
  chmod +x "$TMP/tcbin/$tool"
  gate_tc "$g" 2>/dev/null; d2=$GATE_LEDGER_TOOLCHAIN
  printf '#!/bin/sh\necho "%s 2.0"\n' "$tool" >"$TMP/tcbin/$tool"
  gate_tc "$g" 2>/dev/null; d3=$GATE_LEDGER_TOOLCHAIN
  [[ -n "$d1" && "$d1" != "$d2" && "$d2" != "$d3" ]] \
    && pass "$g: installing $tool, then upgrading it, changes the toolchain key" \
    || fail "$g: the toolchain key ignores $tool (absent '$d1', 1.0 '$d2', 2.0 '$d3'; tools: $GATE_INPUT_TOOLS)"
done
rm -f "$TMP/tcbin/node" "$TMP/tcbin/tmux"
for t in go node swift jq ars posix shell tmux; do unset "_GATE_LEDGER_TC_$t"; done
unset _GATE_LEDGER_TC_DIGEST _GATE_LEDGER_TC_ARGS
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
# A suite testing a package whose tests walk the whole repository
# (GATE_LEDGER_GO_WHOLE_TREE_TESTS) is keyed on the whole tree.
mkdir -p "$R/tools/onboarding-factory/internal/matrix"
printf 'package matrix\n' >"$R/tools/onboarding-factory/internal/matrix/m.go"
printf 'go test ./tools/onboarding-factory/internal/matrix/ -run X\n' >"$R/tools/lib/w-mutations_test.sh"
out=$(gate_ledger_suite_inputs tools/lib/w-mutations_test.sh 2>&1); st=$?
# Exit 3 from the guard itself, not from `go list` failing afterwards (this
# repo has no Go module, so go list would fail too).
[[ "$st" == 3 ]] && has "walk the whole repository" "$out" && ! has "go list failed" "$out" \
  && pass "a suite testing a whole-repo-walking package is unbounded" \
  || { fail "a suite testing internal/matrix kept a bounded set (exit $st)"; echo "$out" | indent; }
rm -rf "$R/tools"
# go.work is read by Go's own parser: a quoted `use` path names a module as
# much as a bare one does, and its go.mod must not drop out of the Go keys.
printf 'go 1.26\nuse "./m"\nuse (\n\t./n // a module\n)\n' >"$R/go.work"
mkdir -p "$R/m" "$R/n"
printf 'module m\n' >"$R/m/go.mod"
printf 'module n\n' >"$R/n/go.mod"
out=$(gate_ledger_workspace_modfiles 2>&1); st=$?
[[ "$st" == 0 ]] && grep -qxF m/go.mod <<<"$out" && grep -qxF n/go.mod <<<"$out" \
  && pass "every go.work module's go.mod is listed, a quoted use path included" \
  || { fail "a go.work module's go.mod is missing (exit $st)"; echo "$out" | indent; }
# It is loud (exit 2) whenever it cannot vouch for the module list, never
# shorter: a Use entry without a usable DiskPath (a stub go prints the JSON),
# a `use` path that is absolute or leaves the repository, and a root it
# cannot find. Each of these returned 0 with modules missing before review
# round 2.
mkdir -p "$TMP/gostub" "$TMP/outside" "$TMP/nogit"
printf '#!/bin/sh\nprintf "%%s\\n" "$GOSTUB_JSON"\n' >"$TMP/gostub/go"
chmod +x "$TMP/gostub/go"
printf 'module o\n' >"$TMP/outside/go.mod"
bad=""
for js in '{"Use":[{"Path":"./m"}]}' '{"Use":[{"DiskPath":"./m"},{"DiskPath":null}]}' '{"Use":[{"DiskPath":7}]}' '{"Use":[{"DiskPath":""}]}'; do
  out=$(export PATH="$TMP/gostub:$PATH" GOSTUB_JSON="$js"; gate_ledger_workspace_modfiles 2>&1); st=$?
  [[ "$st" == 2 ]] && has "gate-ledger:" "$out" || bad="$bad [$js: exit $st]"
done
[[ -z "$bad" ]] && pass "a go.work Use entry without a usable DiskPath is loud (exit 2)" \
  || fail "a go.work Use entry without a usable DiskPath was not loud:$bad"
bad=""
for use in "$TMP/outside" ../outside ./m/../../outside; do
  printf 'go 1.26\nuse ./m\nuse %s\n' "$use" >"$R/go.work"
  out=$(gate_ledger_workspace_modfiles 2>&1); st=$?
  # Go cleans the path (`//` in a TMPDIR), so the message is matched, not $use.
  [[ "$st" == 2 ]] && has "go.work uses" "$out" || bad="$bad [use $use: exit $st]"
done
[[ -z "$bad" ]] && pass "an absolute go.work use path, or one leaving the repository, is loud (exit 2)" \
  || fail "a go.work use path outside the repository was not loud:$bad"
printf 'go 1.26\nuse ./m\nuse .\n' >"$R/go.work"
printf 'module root\n' >"$R/go.mod"
out=$(gate_ledger_workspace_modfiles 2>&1); st=$?
[[ "$st" == 0 ]] && grep -qxF go.mod <<<"$out" && grep -qxF m/go.mod <<<"$out" \
  && pass "use . still lists the root module" || { fail "use . broke the module list (exit $st)"; echo "$out" | indent; }
rm -f "$R/go.mod"
printf 'go 1.26\nuse ./m\n' >"$R/go.work"
# An empty GATE_LEDGER_ROOT (gate_ledger_open ... off sets one) resolves the
# root from git, as gate_ledger_suite_inputs does, never from the directory
# it happens to run in.
out=$(cd "$R/a" && GATE_LEDGER_ROOT="" gate_ledger_workspace_modfiles 2>&1); st=$?
[[ "$st" == 0 ]] && grep -qxF go.work <<<"$out" && grep -qxF m/go.mod <<<"$out" \
  && pass "an empty root, from a subdirectory: the root comes from git" \
  || { fail "an empty root in a subdirectory lost the module list (exit $st)"; echo "$out" | indent; }
printf 'go 1.26\nuse ./m\n' >"$TMP/nogit/go.work"
out=$(export GIT_CEILING_DIRECTORIES="$TMP"; cd "$TMP/nogit" && GATE_LEDGER_ROOT="" gate_ledger_workspace_modfiles 2>&1); st=$?
[[ "$st" == 2 ]] && has "gate-ledger:" "$out" \
  && pass "an empty root outside a git work tree is loud (exit 2)" \
  || { fail "an empty root outside a git work tree answered $st"; echo "$out" | indent; }
rm -rf "$R/go.work" "$R/m" "$R/n"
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
  line ~ /^[[:space:]]*(run_gate|run_gate_scoped)[[:space:]]/ {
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
# The Go workspace's modules, from `go list -m`, not from gate-ledger.sh's own
# reading of go.work.
modfiles=$(go list -m -f '{{.Dir}}' 2>/dev/null | while IFS= read -r d; do
  d=$(cd "$d" && pwd -P); printf '%s/go.mod\n' "${d#"$(pwd -P)"/}"; done)
[[ $(grep -c . <<<"$modfiles") -ge 2 ]] || fail "go list -m found fewer than two workspace modules — the comparison cannot run"

printf '%s\n' "$TRACKED" >"$TMP/tracked.txt"
# only_tracked — the lines on stdin that name a tracked file.
only_tracked() { awk 'NR == FNR { t[$0] = 1; next } ($0 in t)' "$TMP/tracked.txt" -; }

# The second shape below, as one awk program over a tree's test sources (the
# tracked-file list first). Per source: every quoted literal is a piece, and
# so is every run of literals separated by commas alone, joined with `/`
# (`'..', '..', 'core'` is `../../core`), across line breaks. A run that
# resolves to a tracked directory or to the repository root, against the
# source's directory, the root (when it has a `/`) or a directory found so
# far, is a base; so is the directory a Swift
# `URL(fileURLWithPath: #filePath)` reaches through N
# `.deletingLastPathComponent()` calls. Every piece is then resolved against
# every base, and a tracked file outside GL_TREE is a read. Comment lines and
# trailing `// ...` comments are skipped, as is a template literal's
# interpolated part (only the text after its last `}` is kept).
cat >"$TMP/literal-reads.awk" <<'AWK'
function norm(p,   n, i, parts, out, k, s, r) {
  n = split(p, parts, "/"); k = 0
  for (i = 1; i <= n; i++) {
    s = parts[i]
    if (s == "" || s == ".") continue
    if (s == "..") { if (k == 0) return "!"; k--; continue }
    out[++k] = s
  }
  if (k == 0) return "."
  r = out[1]
  for (i = 2; i <= k; i++) r = r "/" out[i]
  return r
}
function under(b, p) { return (b == ".") ? p : b "/" p }
function addpiece(p) {
  if (p !~ /^[A-Za-z0-9_.@+\/-]+$/ || p ~ /^\//) return
  if (!(p in ispiece)) { ispiece[p] = 1; pieces[++np] = p }
}
function endrun() {
  if (rn > 0) { addpiece(run); isrun[run] = 1 }
  run = ""; rn = 0
}
function lit(s,   rest) {
  if (s ~ /\$\{/) {
    endrun(); rest = s; sub(/^.*\}/, "", rest); sub(/^\/+/, "", rest); addpiece(rest); return
  }
  addpiece(s)
  if (rn == 0) run = s; else run = run "/" s
  rn++
}
function addbase(b) {
  if (b == "!" || (b != "." && !(b in isdir)) || (b in isbase) || nb >= 64) return 0
  isbase[b] = 1; bases[++nb] = b
  return 1
}
function emit(c) {
  if ((c in tracked) && c != tree && index(c, tree "/") != 1) print c
}
function flush(   fdir, t, chain, k, i, j, b, p, round, grew) {
  endrun()
  fdir = cur
  if (fdir ~ /\//) sub(/\/[^\/]*$/, "", fdir); else fdir = "."
  t = text
  while (match(t, /#filePath\)([[:space:]]*\.deletingLastPathComponent\(\))+/)) {
    chain = substr(t, RSTART, RLENGTH); t = substr(t, RSTART + RLENGTH)
    k = gsub(/deletingLastPathComponent/, "", chain)
    b = fdir
    for (i = 1; i < k; i++) b = b "/.."
    addbase(norm(b))
  }
  for (round = 1; round <= 4; round++) {
    grew = 0
    for (i = 1; i <= np; i++) {
      p = pieces[i]
      if (!(p in isrun)) continue
      grew += addbase(norm(under(fdir, p)))
      if (p ~ /\//) grew += addbase(norm(p))
      for (j = 1; j <= nb; j++) grew += addbase(norm(under(bases[j], p)))
    }
    if (!grew) break
  }
  for (i = 1; i <= np; i++) {
    p = pieces[i]
    emit(norm(under(fdir, p)))
    if (p ~ /\//) emit(norm(p))
    for (j = 1; j <= nb; j++) emit(norm(under(bases[j], p)))
  }
  delete ispiece; delete isrun; delete pieces; delete isbase; delete bases
  np = 0; nb = 0; text = ""; run = ""; rn = 0; carry = 0
}
BEGIN { tree = ENVIRON["GL_TREE"] }
NR == FNR { tracked[$0] = 1; p = $0; while (sub(/\/[^\/]*$/, "", p)) isdir[p] = 1; next }
FNR == 1 { if (cur != "") flush(); cur = FILENAME }
/^[[:space:]]*(\/\/|\*|\/\*)/ { next }
{
  line = $0
  sub(/[[:space:]]\/\/[[:space:]].*$/, "", line)
  text = text " " line
  first = 1
  while (match(line, /'[^']*'|"[^"]*"|`[^`]*`/)) {
    gap = substr(line, 1, RSTART - 1)
    if (first) { if (!(carry && gap ~ /^[[:space:]]*$/)) endrun() }
    else if (gap !~ /^[[:space:]]*,[[:space:]]*$/) endrun()
    lit(substr(line, RSTART + 1, RLENGTH - 2))
    line = substr(line, RSTART + RLENGTH)
    first = 0
  }
  carry = (!first && line ~ /^[[:space:]]*,[[:space:]]*$/)
  if (!carry) endrun()
}
END { if (cur != "") flush() }
AWK

# script_reads <tree> — tracked files outside <tree> that its `npm test`
# reaches through shell: the paths in the test script itself (with pretest,
# posttest and every `npm run X` they name, with X's own pre and post), and
# the paths in every shell file those name, followed through each shell file
# (`source`/`.` included) up to GATE_LEDGER_SUITE_SCAN_LIMIT files. Exit 2,
# said why, when package.json cannot be read or the walk overflows.
script_reads() {
  local tree="$1" pj="$1/package.json" queue=(pretest test posttest) seen=" " cmds="" n cmd x
  [[ -f "$pj" ]] || return 0
  while [[ ${#queue[@]} -gt 0 ]]; do
    n=${queue[0]}
    queue=("${queue[@]:1}")
    [[ "$seen" == *" $n "* ]] && continue
    seen="$seen$n "
    cmd=$(jq -r --arg n "$n" '.scripts[$n] // empty' "$pj") || { echo "cannot read $pj" >&2; return 2; }
    [[ -n "$cmd" ]] || continue
    cmds="$cmds$cmd"$'\n'
    for x in $(grep -oE 'npm (run|run-script) [A-Za-z0-9:_.-]+' <<<"$cmd" | awk '{ print $3 }'); do
      queue+=("pre$x" "$x" "post$x")
    done
    if grep -qE '(^|[^A-Za-z-])npm (test|t)([^A-Za-z-]|$)' <<<"$cmd"; then queue+=(pretest test posttest); fi
  done
  local found f c first k=0 scanned=$'\n' files=()
  found=$(printf '%s\n' "$cmds" | GL_FDIR="$tree" awk -f "$DIR/gate-ledger-tokens.awk" |
    awk -F '\t' '$1 == "P" { print $2 }' | only_tracked)
  while :; do
    while IFS= read -r c; do
      [[ -n "$c" ]] || continue
      [[ "$c" == "$tree"/* ]] || printf '%s\n' "$c"
      case "$c" in
        *.sh | *.bash) ;;
        *.*) continue ;;
        *)
          first=""
          IFS= read -r first <"$c" 2>/dev/null || true
          [[ "$first" == '#!'*sh* ]] || continue ;;
      esac
      [[ "$scanned" == *$'\n'"$c"$'\n'* ]] || { scanned="$scanned$c"$'\n'; files+=("$c"); }
    done <<<"$found"
    [[ ${#files[@]} -gt 0 ]] || break
    f=${files[0]}
    files=("${files[@]:1}")
    k=$((k + 1))
    if [[ "$k" -gt "$GATE_LEDGER_SUITE_SCAN_LIMIT" ]]; then
      echo "$tree's npm test reaches more than $GATE_LEDGER_SUITE_SCAN_LIMIT shell files" >&2
      return 2
    fi
    found=$(GL_FDIR="${f%/*}" awk -f "$DIR/gate-ledger-tokens.awk" "$f" | awk -F '\t' '$1 == "P" { print $2 }' | only_tracked)
  done
  return 0
}

# literal_reads <dir> — repo files outside <dir> that its tests read, as far
# as literals show. Exit 2 when an extraction could not run. Three shapes:
#   1. a path literal in a test source, resolved against the repository root
#      and the test's own directory; `join(ROOT, 'a', 'b')` is read as `a/b`;
#   2. a literal joined onto a directory the same source names: a bare file
#      name passed to a helper that joins a repo directory (`goSrc('x.go')`
#      over `join(…, '..', '..', 'core', 'domain', 'session', ...parts)`),
#      a path joined onto a directory constant (`join(GO_DIR, 'cmd', 'x.go')`),
#      a name joined onto the root (`join(REPO_ROOT, '.dockerignore')`), or
#      onto a Swift `#filePath` + `.deletingLastPathComponent()` chain
#      (the awk program above);
#   3. what `npm test` reaches through shell (script_reads).
# Known gaps — a read in any of these shapes is invisible here, so this is a
# floor, not proof: a name or directory held in a variable that no literal in
# the same source names (a parameter, a computed string, a helper defined in
# one file and called with a bare name from another); a directory listed or
# walked from outside the tree (only files count); a test source that is not
# `*.test|spec.(js|mjs|cjs|ts)`, `test/*` or `Tests/*.swift`; and a shell file
# reached other than by a literal path.
literal_reads() {
  local dir="$1" srcs a b c
  srcs=$(git ls-files -- "$dir" | grep -E '\.(test|spec)\.(js|mjs|cjs|ts)$|/tests?/[^/]+\.(js|mjs|cjs|ts|swift)$|/Tests/.*\.swift$' |
    grep -v node_modules) || srcs=""
  a=$(while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    # Comment lines and trailing `// ...` comments out first: a path a
    # comment mentions is not a read.
    sed -E '/^[[:space:]]*(\/\/|\*|\/\*)/d; s/[[:space:]]\/\/[[:space:]].*$//' "$f" |
      sed -E "s/'[[:space:]]*,[[:space:]]*'/\//g; s/\"[[:space:]]*,[[:space:]]*\"/\//g" |
      GL_FDIR="${f%/*}" awk -f "$DIR/gate-ledger-tokens.awk" | awk -F '\t' '$1 == "P" { print $2 }' |
      # A bare file name ("README.md — irrlicht", a window title) is not a
      # repo path here; only a resolved path with a directory part counts.
      awk -v d="$dir/" 'index($0, "/") > 0 && index($0, d) != 1'
  done <<<"$srcs" | only_tracked) || return 2
  b=""
  if [[ -n "$srcs" ]]; then
    # shellcheck disable=SC2086  # one path per line, none with whitespace
    b=$(GL_TREE="$dir" awk -f "$TMP/literal-reads.awk" "$TMP/tracked.txt" $srcs) || return 2
  fi
  c=$(script_reads "$dir") || return 2
  printf '%s\n%s\n%s\n' "$a" "$b" "$c" | awk 'NF' | LC_ALL=C sort -u
}

# What makes the strictness tripwire call a gate script strict: it drives
# shell test suites, or it names the strictness pair. `CI` counts in every
# spelling a script can branch on ($CI, "$CI", ${CI}, ${CI-}, ${CI:-},
# [[ $CI ]]) and never as the start of a longer name ($CIRCLE, CI_FOO).
STRICT_NAMES_RE='shell_lib_suite_run|-mutations_test|MUTATION_FIXTURES_STRICT|[$][{]?CI([^A-Za-z0-9_]|$)'
bad=""
for s in '$CI' '"$CI"' '${CI}' '${CI-}' '${CI:-}' '[[ $CI ]]' 'if [ -n "$CI" ]; then' 'x=$CI' \
         'shell_lib_suite_run tools/lib' 'bash tools/lib/x-mutations_test.sh' 'MUTATION_FIXTURES_STRICT=1'; do
  grep -qE -- "$STRICT_NAMES_RE" <<<"$s" || bad="$bad [missed: $s]"
done
for s in '$CIRCLE' 'CI_FOO=1' '${CI_FOO}' '$CI_BAR' 'echo CI' 'CIRCLE_CI=1'; do
  if grep -qE -- "$STRICT_NAMES_RE" <<<"$s"; then bad="$bad [matched: $s]"; fi
done
[[ -z "$bad" ]] && pass "the strictness tripwire's regex matches every spelling of \$CI and no longer name" \
  || fail "the strictness tripwire's regex is wrong:$bad"

# declared_checks <name> <cmd> — the checks on a gate that has a row, after
# gate_inputs answered it. Appends to the tallies reported below.
declared_checks() {
  local name="$1" cmd="$2" c1 c2 script m tok d w reads p
  # shellcheck disable=SC2086  # a list of toolchain names
  gate_ledger_toolchain $GATE_INPUT_TOOLS 2>/dev/null || badtc="$badtc [$name: $GATE_INPUT_TOOLS]"
  # Strictness: a gate whose own script drives shell test suites, or branches
  # on the strictness pair, must be keyed strict, or a lax run on a dirty tree
  # records a mutation suite that exited 0 without running. Reads the gate's
  # command script only, not what that script runs.
  read -r c1 c2 _ <<<"$cmd"
  script=$c1
  [[ "$c1" == bash ]] && script=${c2:-}
  if [[ -n "$script" && -f "$script" ]] && [[ "$GATE_INPUT_STRICT" != 1 ]] &&
    grep -qE -- "$STRICT_NAMES_RE" "$script"; then
    unstrict="$unstrict [$name: $script]"
  fi
  # Every Go gate covers every workspace module's go.mod.
  case " $GATE_INPUT_TOOLS " in *" go "*)
    while IFS= read -r m; do
      [[ -n "$m" ]] || continue
      covered "$m" "$GATE_INPUT_PATHS" || nomod="$nomod [$name: $m]"
    done <<<"$modfiles" ;;
  esac
  # A `go test` gate over a package whose tests walk the whole repository
  # (GATE_LEDGER_GO_WHOLE_TREE_TESTS) declares the whole tree.
  if [[ "$cmd" == "go test "* ]]; then
    for tok in $cmd; do
      case "$tok" in ./*) ;; *) continue ;; esac
      d=${tok#./}
      d=${d%/...}
      for w in $GATE_LEDGER_GO_WHOLE_TREE_TESTS; do
        case "$w" in "$d" | "$d"/*)
          wholeseen=$((wholeseen + 1))
          grep -qx '\.' <<<"$GATE_INPUT_PATHS" || wholebad="$wholebad [$name tests $w]" ;;
          *) ;; # not under $d
        esac
      done
    done
  fi
  # A package gate (GATE_INPUT_TREE): every repo file its tests read from
  # outside the tree (literal_reads) is inside the set. Two gates share the
  # platforms/macos tree, so trees and (tree, file) reads are counted once.
  if [[ -n "$GATE_INPUT_TREE" ]]; then
    if [[ "$littree_list" != *$'\n'"$GATE_INPUT_TREE"$'\n'* ]]; then
      littree_list="$littree_list$GATE_INPUT_TREE"$'\n'
      littrees=$((littrees + 1))
    fi
    local cache="$TMP/reads.${GATE_INPUT_TREE//\//_}"
    if [[ -f "$cache" ]]; then
      reads=$(cat "$cache")
    elif reads=$(literal_reads "$GATE_INPUT_TREE"); then
      printf '%s\n' "$reads" >"$cache"
    else
      litbroken="$litbroken [$name]"
    fi
    while IFS= read -r p; do
      [[ -n "$p" ]] || continue
      if [[ "$litread_list" != *$'\n'"$GATE_INPUT_TREE:$p"$'\n'* ]]; then
        litread_list="$litread_list$GATE_INPUT_TREE:$p"$'\n'
        litseen=$((litseen + 1))
      fi
      covered "$p" "$GATE_INPUT_PATHS" || litmiss="$litmiss [$name: $p]"
    done <<<"$reads"
  fi
}

undeclared="" outrun="" compared=0 badtc="" unstrict="" nomod="" wholebad="" wholeseen=0
litmiss="" litseen=0 littrees=0 litbroken="" littree_list=$'\n' litread_list=$'\n'
while IFS=$'\t' read -r name re cmd; do
  [[ -n "$name" ]] || continue
  [[ "$re" == '"$SWIFT_GATE_RE"' ]] && re=$swift_re
  [[ "$name" == "macOS Swift build" ]] && re=$swift_re
  rc=0; gate_inputs "$name" || rc=$?
  set_paths=""
  case "$rc" in
    0)
      set_paths=$GATE_INPUT_PATHS
      declared_checks "$name" "$cmd" ;;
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
# nothing: 24, the figure `bash tools/lib/gate-ledger_test.sh | grep
# 'compared the trigger'` printed on 2026-12-22, when the mutation fixtures'
# own triggers went. A gate added or removed moves it;
# set it to the new printed figure.
[[ "$compared" -ge 24 ]] && pass "compared the trigger of $compared cached gates against their sets" \
  || fail "compared only $compared triggers against input sets — the parser is stale"
[[ -z "$outrun" ]] && pass "no gate's --changed trigger matches a tracked file its input set leaves out" \
  || fail "a trigger matches files the input set leaves out:$outrun"
[[ -z "$unstrict" ]] && pass "every gate whose script drives shell test suites is keyed strict" \
  || fail "gates that run shell test suites but are not strict:$unstrict"
[[ -z "$nomod" ]] && pass "every Go gate covers every workspace module's go.mod" \
  || fail "Go gates that leave out a workspace module's go.mod:$nomod"
[[ "$wholeseen" -ge 1 && -z "$wholebad" ]] \
  && pass "every go test gate over a whole-repo-walking package declares the whole tree ($wholeseen)" \
  || fail "a go test gate over a whole-repo-walking package declares less than the whole tree (seen $wholeseen):$wholebad"
[[ -z "$litbroken" ]] && pass "the read extraction ran for every package gate" \
  || fail "the read extraction could not run for:$litbroken"
# Floors, so an extraction that loses reads cannot pass: 6 package trees
# (five web, and platforms/macos for both Swift gates) and 27 distinct
# (tree, file) reads, the figures `bash tools/lib/gate-ledger_test.sh | grep
# 'distinct reads'` printed at #2238. A test that stops reading a file moves
# them; set them to the new printed figures.
[[ "$littrees" -ge 6 && "$litseen" -ge 27 ]] \
  && pass "read $litseen distinct reads from outside their tree out of the tests of $littrees package trees" \
  || fail "found only $litseen distinct reads in $littrees package trees' tests — the extraction is stale"
[[ -z "$litmiss" ]] && pass "every file those tests read from outside their tree is in the gate's set" \
  || fail "tests read files their gate's set leaves out:$litmiss"

# ===========================================================================
echo "== 4. end to end: a sandboxed preflight with every gate stubbed =="
SB="$TMP/sb"; BIN="$TMP/bin"; CALLS="$TMP/calls.log"
new_repo "$SB"
mkdir -p "$SB/tools/lib" "$BIN" "$SB/core" "$SB/replaydata" "$SB/platforms/web" "$SB/platforms/herdr" \
  "$SB/docs" "$SB/tools/onboarding-factory/desktop-helper" "$SB/tools/onboarding-factory/scripts" \
  "$SB/tools/elfdans-drive" "$SB/tools/seed-autonomy-spans" "$SB/tools/autonomy-backfill"
cp tools/preflight.sh "$SB/tools/" &&
  cp tools/lib/gate-budget.sh tools/lib/shell-lib-suite.sh tools/lib/mutation-scope.sh tools/lib/gate-ledger.sh tools/lib/gate-inputs.sh \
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
stub "$SB/tools/third-party-notices.sh" notices
stub "$SB/tools/replay-fixtures.sh" replay
stub "$SB/tools/onboarding-factory/desktop-helper/test.sh" desktop
stub "$SB/tools/onboarding-factory/scripts/smoke-test.sh" smoke
stub "$SB/tools/site-lint.sh" sitelint
mkdir -p "$SB/site" && printf '<html></html>\n' >"$SB/site/index.html"
cat >"$BIN/go" <<'STUB'
#!/usr/bin/env bash
case "${1:-}" in
  version) echo "go version stub"; exit 0 ;;
  list | env) exit 0 ;;
  work) printf '{"Use":[{"DiskPath":"./core"}]}\n'; exit 0 ;;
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
# The static-site lint tests gate runs exactly one tools/lib file, so it is
# keyed as the suite runner keys that file (the GK_SUITE path).
cat >"$SB/tools/lib/site-lint_test.sh" <<'T'
echo "file site-lint-test" >>"$STUB_CALLS"; exit 0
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
# pf [NAME=VALUE...] <preflight args> — run the sandboxed preflight. Leading
# NAME=VALUE words go into its environment after `env -u`, which otherwise
# strips the strictness pair from whatever environment this test runs in.
pf() {
  local e=()
  while [[ "${1-}" =~ ^[A-Z_][A-Z0-9_]*= ]]; do e+=("$1"); shift; done
  : >"$CALLS"
  OUT=$(cd "$SB" && env -u CI -u MUTATION_FIXTURES_STRICT -u PREFLIGHT_LEDGER PATH="$BIN:$PATH" \
          STUB_CALLS="$CALLS" HERDR_SESSION=qa-none BUDGET_TERM_GRACE_SECONDS=1 \
          ${e[@]+"${e[@]}"} bash tools/preflight.sh "$@" 2>&1)
  ST=$?
  RAN=$(cat "$CALLS")
}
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
pf PREFLIGHT_LEDGER=off --only arch; pf PREFLIGHT_LEDGER=off --only arch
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
pf STUB_RC=1 --only arch
[[ "$(row "ARS architecture gate")" == FAIL ]] || fail "precondition: the stub should FAIL"
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "after a FAIL the gate runs again" || fail "a FAIL was recorded as a pass"
printf 'package core // timeout case\n' >"$SB/core/x.go"
pf STUB_SLEEP=6 --only arch --budget 2
[[ "$(row "ARS architecture gate")" == TIMEOUT ]] || { fail "precondition: the stub should TIMEOUT"; echo "$OUT" | tail -8 | indent; }
pf --only arch
[[ "$(row "ARS architecture gate")" == PASS ]] && has "ars " "$RAN" \
  && pass "after a TIMEOUT the gate runs again" || fail "a TIMEOUT was recorded as a pass"

echo "-- 4h. a gate whose inputs change while it runs is not recorded --"
# The stub appends to a declared input while it runs; putting the file back
# afterwards restores the inputs the gate STARTED from, so a pass recorded
# under that starting key would now read CACHED for a tree it never saw whole.
printf 'package core // touch case\n' >"$SB/core/x.go"
pf STUB_TOUCH="$SB/core/x.go" --only arch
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
# Strict, because the rig smoke test is a strict gate (4m).
pf MUTATION_FIXTURES_STRICT=1 --only go; pf MUTATION_FIXTURES_STRICT=1 --only go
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
pf STUB_SLEEP=6 --only go --budget 2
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
[[ "$(grep -c '^file a' <<<"$RAN")" == 1 ]] && ! has "CACHED" "$(grep '^== tools/lib' <<<"$OUT")" \
  && pass "lax: a runs on the second run too — nothing was recorded" \
  || { fail "a lax run recorded a tools/lib pass"; echo "$OUT" | grep -E '^== |shell-lib-suite' | indent; }
pf MUTATION_FIXTURES_STRICT=1 --only tools; pf MUTATION_FIXTURES_STRICT=1 --only tools
[[ "$ST" == 0 ]] && ! grep -q '^file' <<<"$RAN" && [[ "$(row "tools/lib shell-lib tests")" == PASS ]] \
  && grep -q 'cached 2.*excluded 2 (\*-mutations_test\.sh)' <<<"$OUT" \
  && pass "strict: a and site-lint_test.sh CACHED on the second run, and the census counts them beside the suites it leaves out" \
  || { fail "strict: a was not cached (exit $ST)"; echo "$RAN" | indent; echo "$OUT" | grep -E '^== |shell-lib-suite' | indent; }
# The mutation suites, which only --chunk or --changed starts: b passes, and c
# skips itself.
pf --chunk 1/1; pf --chunk 1/1
[[ "$ST" == 0 ]] && ! grep -q '^file b' <<<"$RAN" && grep -q '^file c' <<<"$RAN" \
  && pass "a mutation suite is CACHED on the second --chunk run, and one that skips itself ran again" \
  || { fail "--chunk 1/1: b was not cached or c was (exit $ST)"; echo "$RAN" | indent; echo "$OUT" | grep -E '^== |shell-lib-suite' | indent; }
grep -qE '^== tools/lib/b-mutations_test.sh == CACHED [0-9a-f]{12} \(passed ' <<<"$OUT" \
  && pass "the file line reads CACHED <hash> (passed <timestamp>)" || fail "no CACHED line for b-mutations_test.sh"
census=$(grep '^shell-lib-suite: tools/lib — ' <<<"$OUT")
grep -q 'self-skipped 1 (c-mutations_test\.sh), cached 1' <<<"$census" \
  && pass "the census counts the cached suite and the self-skip" \
  || { fail "the census has no cached column"; echo "$census" | indent; }
[[ "$(row "tools/lib mutation suites")" == PASS && "$(row "tools/lib fixtures that skipped themselves")" == SKIP ]] \
  && pass "the suite row is PASS and the self-skip row still prints" \
  || { fail "suite row '$(row "tools/lib mutation suites")', self-skip row '$(row "tools/lib fixtures that skipped themselves")'"; }
grep -q 'c-mutations_test.sh' "$LEDGER" && fail "a self-skip was recorded in the ledger" \
  || pass "the self-skipping file has no record"
pf --only tools
! grep -q '^file a' <<<"$RAN" && pass "a lax run may use strict records" || fail "a lax run ignored strict records"

echo "-- 4m. a gate that drives shell test suites is recorded only from a strict run --"
# version.json is declared by the rig smoke test alone.
printf '{"v": 2}\n' >"$SB/version.json"
pf --only go; pf --only go
[[ "$(row "recording-rig smoke test")" == PASS ]] && has "smoke " "$RAN" && has "not a strict run" "$OUT" \
  && pass "lax: the smoke test runs again, and the run says why it was not recorded" \
  || { fail "a lax smoke-test pass was recorded"; echo "$OUT" | tail -12 | indent; }
pf MUTATION_FIXTURES_STRICT=1 --only go
pf --only go
[[ "$(row "recording-rig smoke test")" == CACHED ]] && ! has "smoke " "$RAN" \
  && pass "strict: recorded, and a lax run may use the record" || fail "a strict smoke-test pass was not recorded"

echo "-- 4n. a gate that is one tools/lib file shares that file's strict-only record --"
printf '<html>edited</html>\n' >"$SB/site/index.html"
pf --only site; pf --only site
[[ "$(row "static-site lint")" == CACHED ]] || fail "precondition: the plain site lint should be CACHED on the second lax run"
[[ "$(row "static-site lint tests")" == PASS ]] && has "file site-lint-test" "$RAN" \
  && pass "lax: the one-file gate runs again — it was not recorded" \
  || { fail "a lax pass of a one-file tools/lib gate was recorded"; echo "$OUT" | tail -12 | indent; }
pf MUTATION_FIXTURES_STRICT=1 --only site
pf --only site
[[ "$(row "static-site lint tests")" == CACHED ]] && ! has "file site-lint-test" "$RAN" \
  && pass "strict: recorded under the file's own id, and a lax run uses it" || fail "a strict one-file gate pass was not recorded"
grep -q $'^tools/lib/site-lint_test.sh\tfull\tstrict\t' "$LEDGER" \
  && pass "the record is the file's (id tools/lib/site-lint_test.sh, strict)" || fail "the one-file gate's record is not the file's"

echo
if [[ "$fails" -eq 0 ]]; then
  echo "gate-ledger_test: ALL PASS"
else
  echo "gate-ledger_test: $fails FAILED" >&2
  exit 1
fi
