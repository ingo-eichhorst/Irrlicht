#!/usr/bin/env bash
# agent-install-mutations_test.sh — committed mutation fixture for #2230: the
# checks tools/onboarding-factory/scripts/lib/agent-install.sh adds. Each row
# removes one rule from the library and requires agent-install_test.sh to go
# red with the named message; the post-restore tree check is mutate.sh's.
#
#   1. the version-equality check dropped → a wrong reported version installs;
#   2. the mismatch branch's cleanup dropped → a prefix (and its .tmp dir) stays;
#   3. the reuse test dropped → a correct existing prefix is refused/reinstalled;
#   4. the complete-marker test dropped → a mismatched prefix is overwritten;
#   5. `-g` added to the npm argv → the global-install guard names it;
#   6. opencode-v2 read by running its binary → the 2.x binary executes;
#   7. the install-failure cleanup dropped → a failed uv install leaves its prefix;
#   8. mv replaced by cp → the binary is verified while its temp dir still exists;
#   9. the preflight trigger losing the library.
#
# Each row was run against the library on the commit that added this file; the
# PR body carries the output. preflight_trigger_check (every mode, mutates
# nothing) requires tools/preflight.sh's fixture_gate to fire on every file a
# row mutates, so a push editing only the library cannot skip this fixture.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="agent-install-mutations"
LIB="tools/onboarding-factory/scripts/lib/agent-install.sh"
UNIT="tools/lib/agent-install_test.sh"
TRIGGER_PROBES=("$LIB" "tools/onboarding-factory/scripts/agent-install.sh" "$UNIT")

preflight_trigger_check() {
  local pf="$REPO_ROOT/tools/preflight.sh" re probe bad=0
  re="$(grep -a -B1 -F '"agent-install mutation fixture" bash tools/lib/agent-install-mutations_test.sh' "$pf" \
        | sed -nE "s/^[[:space:]]*fixture_gate '([^']*)'.*/\1/p")"
  if [[ -z "$re" || "$re" == *$'\n'* ]]; then
    echo "FAIL: preflight-trigger: COULD NOT LOOK — want exactly one fixture_gate line for the"
    echo "      agent-install mutation fixture in $pf"
    return 1
  fi
  for probe in "${TRIGGER_PROBES[@]}"; do
    if ! grep -qE -- "$re" <<<"$probe"; then
      echo "FAIL: preflight-trigger: the agent-install gate does NOT fire on $probe. Regex: $re"
      bad=1
    fi
  done
  if grep -qE -- "$re" <<<"tools/onboarding-factory/scripts/precheck.sh"; then
    echo "FAIL: preflight-trigger: the agent-install gate fires on precheck.sh too — it has stopped scoping. Regex: $re"
    bad=1
  fi
  [[ $bad -eq 0 ]] && echo "ok  preflight-trigger (the gate fires on all ${#TRIGGER_PROBES[@]} files and still scopes)"
  return $bad
}

preflight_trigger_check
trigger_rc=$?
[[ "${1:-}" == "--trigger-only" ]] && exit "$trigger_rc"

[[ -x "$MUTATE_SH" ]] || { echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2; exit 1; }

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean tree." >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (rows skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit "$trigger_rc"
fi

fails=$trigger_rc

# assert_red <label> <file> <anchor> <replacement> <want>...
assert_red() {
  local label="$1" out rc want
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "bash $UNIT 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  shift 4
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc): a stale or ambiguous anchor."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "FAIL:" <<<"$out"; then
    echo "FAIL: $label — the unit test stayed GREEN (or could not run) under the mutation."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if grep -qE 'syntax error|command not found' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the shell parse, not the guard."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — red, but not with the expected message."
      echo "      wanted to find: $want"
      echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
    fi
  done
  echo "ok  $label ($# reason(s))"
}

# ── 1. the version-equality check dropped ──
assert_red "version-equality check dropped" "$LIB" \
  $'  if [[ "$got" != "$version" ]]; then\n    rm -rf "$tmp" "$prefix"' \
  $'  if false; then\n    rm -rf "$tmp" "$prefix"' \
  "FAIL: exit 2 — expected [2] got [0]"

# ── 2. the mismatch branch's cleanup dropped ──
assert_red "mismatch cleanup dropped" "$LIB" \
  $'    rm -rf "$tmp" "$prefix"\n    echo "agent-install: requested' \
  $'    : \n    echo "agent-install: requested' \
  "FAIL: no prefix and no .tmp.* behind"

# ── 3. the reuse test dropped ──
assert_red "reuse test dropped" "$LIB" \
  $'      if [[ "$got" == "$version" ]]; then\n        printf' \
  $'      if false; then\n        printf' \
  "FAIL: second call exits 0"

# ── 4. the complete-marker test dropped ──
assert_red "complete-marker test dropped" "$LIB" \
  '    if [[ -f "$prefix/.complete" ]]; then' '    if false; then' \
  "FAIL: exit 2 — expected [2] got [0]"

# ── 5. -g added to the npm argv ──
assert_red "-g added to npm" "$LIB" \
  'npm install --prefix "$prefix" --no-audit' 'npm install -g --prefix "$prefix" --no-audit' \
  "FAIL: never -g"

# ── 6. opencode-v2 verified by running its binary ──
assert_red "opencode-v2 binary executed" "$LIB" \
  'AI_BIN=opencode2; AI_FIELD="@pkg"' 'AI_BIN=opencode2; AI_FIELD=2' \
  "FAIL: no opencode2 binary ran"

# ── 7. the install-failure cleanup dropped ──
assert_red "install-failure cleanup dropped" "$LIB" \
  $'    rm -rf "$tmp" "$prefix"\n    echo "agent-install: installing' \
  $'    : \n    echo "agent-install: installing' \
  "FAIL: uv: nothing behind a failed install"

# ── 8. the prefix copied instead of moved: the temp dir survives, so a binary
#      that only works under it is never caught at its served path ──
assert_red "copy instead of move before verifying" "$LIB" \
  '! mv "$work" "$prefix"; then' '! cp -Rp "$work" "$prefix"; then' \
  "FAIL: a binary that only works under the temp path exits 2"

# ── 9. the preflight trigger losing the library ──
out="$(cd "$REPO_ROOT" && "$MUTATE_SH" tools/preflight.sh 'scripts/(lib/)?agent-install\.sh$' 'scripts/agent-install\.sh$' \
  bash -c "bash tools/lib/$NAME""_test.sh --trigger-only 2>&1; true" 2>&1)"; rc=$?
if [[ $rc -eq 0 ]] && grep -qF "the agent-install gate does NOT fire on $LIB" <<<"$out"; then
  echo "ok  the preflight trigger losing the library (1 reason(s))"
else
  echo "FAIL: the preflight trigger losing the library — rc=$rc"; echo "$out" | sed 's/^/      | /'; fails=$((fails + 1))
fi

if [[ $fails -gt 0 ]]; then echo "$NAME: $fails FAILED"; exit 1; fi
echo "$NAME: ALL PASS"
