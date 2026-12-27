#!/usr/bin/env bash
# fuzz_test.sh — tools/fuzz.sh runs every fuzz target of a module, reports each
# one that fails, and never passes when it ran none.
#
# Drives the real script on a throwaway module, one second per target.
set -uo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE

NAME=fuzz_test
cd "$(dirname "$0")/../.." || { echo "FAIL: cannot cd to the repo root" >&2; exit 1; }
command -v go >/dev/null || { echo "FAIL: $NAME — go is not installed" >&2; exit 1; }
fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() { printf 'FAIL: %s\n%s\n' "$1" "${OUT:-}"; fails=$((fails + 1)); }
WORK=$(mktemp -d) || exit 1
trap 'rm -rf "$WORK"' EXIT
export GOWORK=off GOFLAGS=-mod=mod

mkdir -p "$WORK/a" "$WORK/b"
printf 'module fuzztest\n\ngo 1.21\n' >"$WORK/go.mod"
# target <package> <name> <body>
target() {
  printf 'package %s\n\nimport "testing"\n\nfunc %s(f *testing.F) {\n\tf.Add("seed")\n\tf.Fuzz(func(t *testing.T, s string) { %s })\n}\n' "$1" "$2" "$3" >"$WORK/$1/$2_test.go"
}
run() { OUT=$(tools/fuzz.sh "$@" 2>&1); RC=$?; }

printf 'package a\n' >"$WORK/a/a.go"
printf 'package b\n' >"$WORK/b/b.go"
run 1 "$WORK"
if [[ $RC -eq 1 && "$OUT" == *"found no fuzz target"* ]]; then pass "a module without a target is not a pass"; else fail "a module without a target passed (rc $RC)"; fi

target a FuzzFine ''
target b FuzzAlsoFine ''
run 1 "$WORK"
if [[ $RC -eq 0 && "$OUT" == *"== FuzzFine (fuzztest/a)"* && "$OUT" == *"== FuzzAlsoFine (fuzztest/b)"* && "$OUT" == *"2 target(s) ran"* ]]; then
  pass "every target of every package runs"
else
  fail "not every target ran (rc $RC)"
fi

target a FuzzBroken 'if s != "seed" { panic(s) }'
run 1 "$WORK"
if [[ $RC -eq 1 && "$OUT" == *"FuzzBroken (fuzztest/a)"* && "$OUT" == *"2 target(s) found nothing, 1 failed"* ]]; then
  pass "a target that panics on a mutated input fails the run, and the others still run"
else
  fail "a target that panics did not fail the run (rc $RC)"
fi

printf 'package b\n\nfunc broken() { return 1 }\n' >"$WORK/b/b.go"
run 1 "$WORK"
if [[ $RC -eq 1 && "$OUT" == *"could not list the targets"* ]]; then pass "a module that does not compile is not a pass"; else fail "a module that does not compile passed (rc $RC)"; fi

run 0 "$WORK"
if [[ $RC -eq 1 && "$OUT" == *"not a number of seconds"* ]]; then pass "zero seconds is refused"; else fail "zero seconds was accepted (rc $RC)"; fi

echo
if [[ $fails -eq 0 ]]; then echo "ALL PASS"; else echo "$fails FAILED"; exit 1; fi
