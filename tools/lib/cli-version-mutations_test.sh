#!/usr/bin/env bash
# cli-version-mutations_test.sh — committed mutation fixture for #2228: the
# version checks the onboarding rig and `of` gained.
#
# The resolver's red-first cases were seen red on the base (the PR body
# carries the run). What a red-first test cannot show is that the check it
# proves keeps reaching what it protects. Each mutation below removes one rule
# and requires the named test to go red with the named message:
#
#   resolve_cli_version (tools/onboarding-factory/scripts/lib/cli-version.sh):
#    1. the version check reverted to "non-empty" → the opencode 2.x banner
#       resolves to "opencode" again (cli-version_test.sh);
#    2. the same mutation → the VS Code Copilot shim resolves to "Copilot".
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="cli-version-mutations"

for tool in git jq sqlite3; do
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

fails=0

# judge <label> <mutate-rc> <output> <red-marker> <want>: mutate.sh applied and
# restored; the inner test went red (its own marker says so); and it went red
# for the named reason, not because the mutation broke the build or the parse.
judge() {
  local label="$1" rc="$2" out="$3" red="$4" want="$5"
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
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  echo "ok  $label"
  return 0
}

assert_sh_red() { # <label> <file> <anchor> <replacement> <test-file> <want>
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "bash $5 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "FAIL:" "$6"
}

CLIVER="tools/onboarding-factory/scripts/lib/cli-version.sh"
CLIVER_TEST="tools/onboarding-factory/scripts/lib/cli-version_test.sh"
CHECK='  if [[ ! "$ver" =~ $CLI_VERSION_RE ]]; then'
NONEMPTY='  if [[ -z "$ver" ]]; then'

# ── 1–2. the resolver's version check reverted to "non-empty" ──
assert_sh_red "resolver accepting any non-empty token: opencode 2.x banner" "$CLIVER" \
  "$CHECK" "$NONEMPTY" "$CLIVER_TEST" "FAIL: opencode 2.x banner: prints no version — expected [] got [opencode]"
assert_sh_red "resolver accepting any non-empty token: copilot shim" "$CLIVER" \
  "$CHECK" "$NONEMPTY" "$CLIVER_TEST" "FAIL: copilot shim: prints no version — expected [] got [Copilot]"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
