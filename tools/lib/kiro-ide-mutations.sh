#!/usr/bin/env bash
# kiro-ide-mutations.sh — what kiro-ide-driver-mutations_test.sh and
# kiro-ide-rig-mutations_test.sh share (#2192). Sourced, after `NAME=<suite>`:
# it refuses a tree or host where nothing can be judged, and defines
#
#   assert_red <label> <file> <anchor> <replacement> <want> <command>
#
# tools/lib/mutation-assert.sh does not fit: it looks for `FAIL:` at the start of
# a line, and the tests judged here indent it.
#
# KIRO_IDE_MUTATIONS_ONLY='chat: *' runs only the rows whose label matches.
# shellcheck disable=SC2034  # SCRIPTS and SCRUB_TEST are read by the suites

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

[[ -x "$MUTATE_SH" ]] || { echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2; exit 1; }
for tool in node jq curl perl go; do
  command -v "$tool" >/dev/null || { echo "FAIL: $NAME — $tool is not on PATH, so nothing can be judged" >&2; exit 1; }
done

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0; skipped=0
# bad <label> <what is wrong> <output>
bad() {
  echo "FAIL: $1 — $2"
  sed 's/^/      | /' <<< "$3"
  fails=$((fails + 1))
}

assert_red() {
  local label="$1" want="$5" out rc
  # shellcheck disable=SC2053  # a glob is what the caller gives
  [[ -z "${KIRO_IDE_MUTATIONS_ONLY:-}" || "$label" == ${KIRO_IDE_MUTATIONS_ONLY} ]] || { skipped=$((skipped + 1)); return 0; }
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" bash -c "$6 2>&1; echo TEST_RC=\$?" 2>&1)"; rc=$?
  if [[ $rc -ne 0 ]]; then
    bad "$label" "mutate.sh refused (exit $rc): a stale or ambiguous anchor, not a clean guard" "$out"
  elif [[ "$out" == *"TEST_RC=0"* ]]; then
    bad "$label" "the test stayed GREEN under the mutation" "$out"
  elif [[ "$out" != *"FAIL:"* ]]; then
    bad "$label" "the test ended without reporting a failure: it could not run, which says nothing about the guard" "$out"
  elif grep -qE 'syntax error|SyntaxError|unexpected EOF|unbound variable|command not found|build failed' <<< "$out"; then
    bad "$label" "the mutation broke the program, not the guard" "$out"
  elif [[ "$out" != *"$want"* ]]; then
    bad "$label" "red, but not with the expected message: $want" "$out"
  else
    echo "ok  $label"
  fi
}

finish() {
  echo
  if (( fails > 0 )); then echo "$NAME: $fails FAILED"; exit 1; fi
  if (( skipped > 0 )); then echo "$NAME: passed, but $skipped row(s) were left out: this is no full run"; exit 0; fi
  echo "$NAME: ALL PASS"
}

SCRIPTS="tools/onboarding-factory/scripts"
SCRUB_TEST="$SCRIPTS/lib/kiro-ide-scrub_test.sh"
