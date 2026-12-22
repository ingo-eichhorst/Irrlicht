#!/usr/bin/env bash
# agent-preflight-mutations_test.sh — committed mutation fixture for #2234: the
# unattended-auth probes in tools/onboarding-factory/scripts/lib/agent-preflight.sh.
#
# agent-preflight_test.sh is a new guard with no "before the fix" to run red, so
# each row below removes one rule from the lib and requires the named test to
# go red with the named message (mutations as RUN, not as planned):
#
#   1. the dispatcher answering `ok` for an agent it has no arm for (the default
#      `*) echo ok` shape) → an unknown agent no longer returns 2;
#   2. kiro-cli's expiry comparison dropped → an expired token reads as ok;
#   3. antigravity's expiry comparison dropped → an expired token reads as ok;
#   4. the muse arm deciding ok → the bare-host sweep names muse;
#   5. the keychain probe asking for the secret (-w) → "attributes only" fails;
#   6. the probe bound removed → a hung docker is not cut off within its bound;
#   8. errexit not suspended around the arm → a set -e caller dies on NOT RUN;
#   7. a column in the list with no matching scenarios.json column → the
#      coverage tripwire names the difference.
#
# preflight_trigger_check runs first, in every mode and on a dirty tree too:
# tools/preflight.sh --changed selects this fixture by a regex (its
# fixture_gate line, a selection edge of the mutation-suite gate since #2237),
# and a push editing only a file a row mutates would otherwise skip it (the
# #1209 pattern). tools/mutate.sh owns the mechanics: the stale/ambiguous
# anchor guards and the byte-for-byte restore.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="agent-preflight-mutations"

LIBSH="tools/onboarding-factory/scripts/lib/agent-preflight.sh"
LIBTEST="tools/onboarding-factory/scripts/lib/agent-preflight_test.sh"
TRIGGER_PROBES=("$LIBSH" "$LIBTEST")

preflight_trigger_check() {
  local pf="$REPO_ROOT/tools/preflight.sh" re probe bad=0
  re="$(grep -a -B1 -F '"agent-preflight mutation fixture" bash tools/lib/agent-preflight-mutations_test.sh' "$pf" \
        | sed -nE "s/^[[:space:]]*fixture_gate '([^']*)'.*/\1/p")"
  if [[ -z "$re" || "$re" == *$'\n'* ]]; then
    echo "FAIL: preflight-trigger: COULD NOT LOOK — want exactly one fixture_gate line for the"
    echo "      agent-preflight mutation fixture in $pf; the scan has gone blind, not the trigger wrong"
    return 1
  fi
  for probe in "${TRIGGER_PROBES[@]}"; do
    if ! grep -qE -- "$re" <<<"$probe"; then
      echo "FAIL: preflight-trigger: the agent-preflight gate does NOT fire on $probe — a push editing"
      echo "      only that file skips this fixture. Regex: $re"
      bad=1
    fi
  done
  if grep -qE -- "$re" <<<"tools/onboarding-factory/cmd/of/main.go"; then
    echo "FAIL: preflight-trigger: the agent-preflight gate fires on cmd/of/main.go too — it has stopped scoping. Regex: $re"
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
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (rows skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit "$trigger_rc"
fi

fails=$trigger_rc

judge() {
  local label="$1" rc="$2" out="$3" red="$4" want
  shift 4
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — not that the guard is fine."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "$red" <<<"$out"; then
    if grep -qE 'SH_TEST_RC=[1-9]' <<<"$out"; then
      echo "FAIL: $label — the test exited non-zero WITHOUT reporting a failure: it could not run"
      echo "      under the mutation, which is not evidence about the guard."
    else
      echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
      echo "      what it claims to protect."
    fi
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if grep -qE 'syntax error|unexpected token' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the shell parse, not the guard."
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

assert_sh_red() { # <label> <file> <anchor> <replacement> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "bash $LIBTEST 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "FAIL:" "${@:5}"
}

# 1. no default-ok: an agent with no arm must stay "could not decide".
assert_sh_red "dispatcher answering ok for an unknown agent" "$LIBSH" \
  $'    echo "agent_preflight: unknown agent \'$agent\'" >&2\n    return 2' \
  $'    printf \'ok\\n\'\n    return 0' \
  "FAIL: unknown agent rc — expected [2] got [0]"

# 2. kiro-cli's expiry comparison.
assert_sh_red "kiro-cli expiry comparison dropped" "$LIBSH" \
  'fromdateiso8601 | if . > now then "valid" else "expired" end)' \
  'fromdateiso8601 | "valid")' \
  "FAIL: kiro-cli: expired token"

# 3. antigravity's expiry comparison.
assert_sh_red "antigravity expiry comparison dropped" "$LIBSH" \
  '(if (.expiry_date / 1000) > now then "valid" else "expired" end)' \
  '"valid"' \
  "FAIL: antigravity: expired"

# 4. muse is always NOT RUN.
assert_sh_red "muse arm deciding ok" "$LIBSH" \
  $'  return 1\n}\n\n_ap_arm_junie' \
  $'  return 0\n}\n\n_ap_arm_junie' \
  "FAIL: bare host: muse"

# 5. the keychain probe must never ask for the secret.
assert_sh_red "keychain probe asking for the secret" "$LIBSH" \
  '_ap_run "$tmp" security find-generic-password -s "$svc"' \
  '_ap_run "$tmp" security find-generic-password -w -s "$svc"' \
  "FAIL: claudecode: keychain probed by attributes only"

# 6. the probe bound (this row waits out the 30 s stub once).
assert_sh_red "probe bound removed" "$LIBSH" \
  '    if [ "$i" -ge "$ticks" ]; then' \
  '    if false; then' \
  "FAIL: cut off within its bound"

# 7. a stale column: in the lib's list, not in scenarios.json.
assert_sh_red "column list drifting from meta.min_versions" "$LIBSH" \
  'junie kiro-ide"' \
  'junie kiro-ide ghost"' \
  "FAIL: AGENT_PREFLIGHT_COLUMNS == meta.min_versions keys"

# 8. errexit suspension.
assert_sh_red "errexit left on around the arm" "$LIBSH" \
  $'  case $- in *e*) had_e=1; set +e ;; esac' \
  $'  case $- in *e*) had_e=1 ;; esac' \
  "FAIL: a set -e caller survives a NOT RUN arm"

echo
if [[ "$fails" -gt 0 ]]; then echo "$NAME: $fails FAILED"; exit 1; fi
echo "$NAME: all passed"
