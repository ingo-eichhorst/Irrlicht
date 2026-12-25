#!/usr/bin/env bash
# nightly-mutation-rig.sh — what the two mutation suites of the agents nightly
# (#2231) share: nightly-mutations_test.sh and
# nightly-scheduled-mutations_test.sh. Sourced, not executed.
#
# The caller sets NAME (its file name without _test.sh) and fails=0 first. This
# file refuses to go on in a dirty worktree, builds one unmutated `of` for the
# rows that mutate a script, and defines assert_sh_red and assert_go_red, which
# count into `fails`.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
for tool in git jq go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: $NAME — $tool not found" >&2; exit 1; }
done
[[ -x "$MUTATE_SH" ]] || { echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2; exit 1; }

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

# The driver rows reuse one unmutated `of`: they mutate nightly.sh, not Go.
OF_BIN="$(mktemp "${TMPDIR:-/tmp}/nightly-mut-of.XXXXXX")" || { echo "FAIL: $NAME — cannot create a temp file" >&2; exit 1; }
trap 'rm -f "$OF_BIN"' EXIT
(cd "$REPO_ROOT" && go build -o "$OF_BIN" ./tools/onboarding-factory/cmd/of) || { echo "FAIL: $NAME — cannot build of" >&2; exit 1; }
export NIGHTLY_TEST_REAL_OF="$OF_BIN"

# judge <label> <mutate-rc> <output> <red-marker> <want>...: mutate.sh applied
# and restored; the inner test went red (its own marker says so); and it went
# red for every named reason, not because the mutation broke the build or the
# parse.
judge() {
  local label="$1" rc="$2" out="$3" red="$4" want
  shift 4
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — not that the guard is fine."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "$red" <<<"$out"; then
    if grep -qE '(GO_TEST|SH_TEST)_RC=[1-9]' <<<"$out"; then
      echo "FAIL: $label — the test exited non-zero WITHOUT reporting a failure: it could not run"
      echo "      under the mutation, which is not evidence about the guard."
    else
      echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
      echo "      what it claims to protect."
    fi
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if grep -qE '^# |build failed|undefined:|syntax error' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD or the shell parse, not the guard."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — the test failed, but not with the expected message."
      echo "      wanted to find: $want"
      echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
    fi
  done
  echo "ok  $label ($# reason(s))"
  return 0
}

assert_sh_red() { # <label> <file> <anchor> <replacement> <"test-file half"> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "bash $5 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "FAIL:" "${@:6}"
}

assert_go_red() { # <label> <file> <anchor> <replacement> <run> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "go test ./tools/onboarding-factory/cmd/of/ -run '$5' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "--- FAIL" "${@:6}"
}
