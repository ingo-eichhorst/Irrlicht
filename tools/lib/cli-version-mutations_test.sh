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
#   meta.release_sources / meta.verified_versions (tools/onboarding-factory/
#   cmd/of/versions.go), checked by `of validate` and written by `of agent
#   update`:
#    3. an unknown kind passes the release-source check → `of validate`
#       accepts kind "ftp";
#    4. the version check accepts anything → `of validate` accepts
#       verified_versions.opencode = "opencode";
#    5. the same mutation → `of agent update --verified-version opencode`
#       writes it;
#    6. the matrix-column check never fires → a key that is no column passes;
#    7. a release source's key set unchecked → a misspelt "majr" reads as "no
#       constraint";
#    8. the same mutation → a "Major" (another case, which encoding/json would
#       match) reads as absent to jq;
#    9. `of agent update` ignoring a refused value → the other writes of the
#       same call land;
#   10. the shell resolver's CLI_VERSION_RE drifting from cmd/of's
#       versionPattern → the parity test names both.
#
#   Added by the #2228 review:
#   11. `of agent update` without its capability-model pre-check → a bad
#       --maturity lands after the catalog was rewritten;
#   12. `of validate` reading a null map as an empty one;
#   13. `of validate` without the meta key set → a misspelt map name passes;
#   14. the resolver's reason without the adapter → an arm whose adapter is not
#       its binary is no longer named (cli-version_test.sh);
#   15. --release-source splitting at any "@" → the versioned formula
#       "brew:node@20", which `of validate` accepts, cannot be written.
#
#   Added by the #2228 simplify pass:
#   16. the census lock reading past a manifest jq cannot parse
#       (cli-version_test.sh's own guard);
#   17. `of agent update` writing into a null map → it panics instead of
#       refusing.
#
#   Added by the foreman review of PR #2241:
#   18. `of validate` reading "meta": null as an empty meta → it is no longer
#       a finding;
#   19. `of validate` reading an absent meta as malformed → a catalog with no
#       meta is reported;
#   20. `of agent update` reading adapters.json after its catalog write → a
#       corrupt adapters.json refuses the update with the catalog rewritten;
#   21. tools/preflight.sh's scoped gate for this fixture dropping versions.go
#       → preflight_trigger_check names it.
#
#   Reasons that share a mutation (1–2, 4–5, 7–8) are judged against one run.
#
# preflight_trigger_check runs first, in every mode: tools/preflight.sh
# --changed runs this fixture through a gate scoped by a regex, and a push
# editing only a file a row below mutates would otherwise skip it, leaving a
# stranded anchor to fail first in CI (the #1209 pattern). `--trigger-only`
# runs just that check; row 21 uses it, under a mutation that leaves the tree
# dirty.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="cli-version-mutations"

CLIVER="tools/onboarding-factory/scripts/lib/cli-version.sh"
CLIVER_TEST="tools/onboarding-factory/scripts/lib/cli-version_test.sh"
VERSIONS="tools/onboarding-factory/cmd/of/versions.go"
VERSIONS_TEST="tools/onboarding-factory/cmd/of/versions_test.go"
WRITE="tools/onboarding-factory/cmd/of/write.go"
# Every file a row below mutates (row 21's tools/preflight.sh aside: the suite
# gate's own trigger matches it), plus versions_test.go, whose subtest names
# the Go rows are judged by. A row with a new target adds it here.
TRIGGER_PROBES=("$CLIVER" "$CLIVER_TEST" "$VERSIONS" "$VERSIONS_TEST" "$WRITE")

# preflight_trigger_check: the "cli-version mutation fixture" gate in
# tools/preflight.sh fires on every TRIGGER_PROBES file and still scopes. Reads
# the regex off that gate's fixture_gate line, as test-mac-script_test.sh reads
# the suite's, and refuses to judge when it cannot find exactly one.
preflight_trigger_check() {
  local pf="$REPO_ROOT/tools/preflight.sh" re probe bad=0
  re="$(grep -a -B1 -F '"cli-version mutation fixture" bash tools/lib/cli-version-mutations_test.sh' "$pf" \
        | sed -nE "s/^[[:space:]]*fixture_gate '([^']*)'.*/\1/p")"
  if [[ -z "$re" || "$re" == *$'\n'* ]]; then
    echo "FAIL: preflight-trigger: COULD NOT LOOK — want exactly one fixture_gate line for the"
    echo "      cli-version mutation fixture in $pf; the scan has gone blind, not the trigger wrong"
    return 1
  fi
  for probe in "${TRIGGER_PROBES[@]}"; do
    if ! grep -qE -- "$re" <<<"$probe"; then
      echo "FAIL: preflight-trigger: the cli-version gate does NOT fire on $probe — a push editing"
      echo "      only that file skips this fixture. Regex: $re"
      bad=1
    fi
  done
  # Vacuity guard: a regex matching everything would satisfy every probe above.
  if grep -qE -- "$re" <<<"tools/onboarding-factory/cmd/of/main.go"; then
    echo "FAIL: preflight-trigger: the cli-version gate fires on cmd/of/main.go too — it has stopped scoping. Regex: $re"
    bad=1
  fi
  [[ $bad -eq 0 ]] && echo "ok  preflight-trigger (the gate fires on all ${#TRIGGER_PROBES[@]} files and still scopes)"
  return $bad
}

if [[ "${1:-}" == "--trigger-only" ]]; then
  preflight_trigger_check
  exit $?
fi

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
preflight_trigger_check || fails=$((fails + 1))

# judge <label> <mutate-rc> <output> <red-marker> <want>...: mutate.sh applied
# and restored; the inner test went red (its own marker says so); and it went
# red for every named reason, not because the mutation broke the build or the
# parse. One mutation, one run: a mutation with several reasons names them all.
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

assert_sh_red() { # <label> <file> <anchor> <replacement> <test-file> <want>...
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

CHECK='  if [[ ! "$ver" =~ $CLI_VERSION_RE ]]; then'
NONEMPTY='  if [[ -z "$ver" ]]; then'

# ── 1–2. the resolver's version check reverted to "non-empty" ──
assert_sh_red "resolver accepting any non-empty token" "$CLIVER" \
  "$CHECK" "$NONEMPTY" "$CLIVER_TEST" \
  "FAIL: opencode 2.x banner: prints no version — expected [] got [opencode]" \
  "FAIL: copilot shim: prints no version — expected [] got [Copilot]"

REJECTS='^TestValidateRejectsMalformedVersionMeta$'
REFUSES='^TestAgentUpdateRefusesBadVersionMeta$'

# ── 3. an unknown kind passes the release-source check ──
assert_go_red "release-source check accepting an unknown kind" "$VERSIONS" \
  $'\tif !ok {\n\t\treturn fmt.Errorf("unknown kind %q (want one of %s)", src.Kind, releaseKinds())' \
  $'\tif !ok {\n\t\treturn nil' \
  "$REJECTS" "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_release_source_of_an_unknown_kind"

# ── 4–5. the version check accepting anything ──
assert_go_red "version check accepting anything" "$VERSIONS" \
  $'\tif !versionRe.MatchString(v) {' $'\tif false {' \
  '^(TestValidateRejectsMalformedVersionMeta|TestAgentUpdateRefusesBadVersionMeta)$' \
  "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_verified_version_that_is_not_a_version" \
  "--- FAIL: TestAgentUpdateRefusesBadVersionMeta/a_verified_version_that_is_not_a_version"

# ── 6. the matrix-column check never fires ──
assert_go_red "a key that is no matrix column" "$VERSIONS" \
  $'\t\tif _, ok := columns[agent]; !ok {' $'\t\tif false {' \
  "$REJECTS" "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_verified_version_for_a_key_that_is_not_a_matrix_column"

# ── 7–8. a release source's key set unchecked ──
assert_go_red "release-source key set unchecked" "$VERSIONS" \
  $'\t\tif !releaseSourceFields[k] {' $'\t\tif false {' \
  "$REJECTS" \
  "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_misspelt_field_in_a_release_source" \
  "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_field_name_in_another_case"

# ── 9. of agent update ignoring a refused value ──
assert_go_red "of agent update ignoring a refused value" "$WRITE" \
  $'verifiedVer))\n\tif err != nil {' $'verifiedVer))\n\tif false && err != nil {' \
  "$REFUSES" "--- FAIL: TestAgentUpdateRefusesBadVersionMeta/one_bad_value_among_other_writes"

# ── 10. the shell pattern drifting from the Go one ──
assert_go_red "shell CLI_VERSION_RE drifting from versionPattern" "$CLIVER" \
  "CLI_VERSION_RE='^[0-9]+(\.[0-9]+){1,3}([-+][0-9A-Za-z.-]+)?\$'" \
  "CLI_VERSION_RE='^[0-9]+(\.[0-9]+)+([-+][0-9A-Za-z.-]+)?\$'" \
  '^TestVersionPatternMatchesTheShellResolver$' "the shell resolver's CLI_VERSION_RE is"

# ── 11. of agent update without its capability-model pre-check ──
assert_go_red "of agent update without the capability-model pre-check" "$WRITE" \
  'checkAdapterModelEdit(*maturity, caps, pinTraced); err != nil {' \
  'checkAdapterModelEdit(*maturity, caps, pinTraced); false && err != nil {' \
  "$REFUSES" "--- FAIL: TestAgentUpdateRefusesBadVersionMeta/a_bad_maturity_beside_good_version_values"

# ── 12. a null map read as an empty one ──
assert_go_red "a null map read as an empty one" "$VERSIONS" \
  $'err != nil || entries == nil {\n\t\tadd(catalogRelPath' $'err != nil {\n\t\tadd(catalogRelPath' \
  "$REJECTS" "--- FAIL: TestValidateRejectsMalformedVersionMeta/release_sources_that_is_null"

# ── 13. of validate without the meta key set ──
assert_go_red "of validate without the meta key set" "$VERSIONS" \
  $'\t\tif !allowedMetaKeys[k] {' $'\t\tif false {' \
  "$REJECTS" "--- FAIL: TestValidateRejectsMalformedVersionMeta/a_misspelt_map_name"

# ── 14. the resolver's reason without the adapter ──
assert_sh_red "resolver reason without the adapter" "$CLIVER" \
  'could not parse a version for $adapter (from ${bin})' 'could not parse a version (from ${bin})' \
  "$CLIVER_TEST" "FAIL: vibe arm for mistral-vibe-v3: the reason names [mistral-vibe-v3]"

# ── 15. --release-source splitting at any "@" ──
assert_go_red "--release-source splitting at any @" "$VERSIONS" \
  'at > 0 && majorRe.MatchString(rest[at+1:]) {' 'at > 0 {' \
  '^TestParseReleaseSource$' 'parseReleaseSource("brew:node@20")'

# ── 16. the census reading past a manifest it cannot parse ──
assert_sh_red "census ignoring find/jq's exit status" "$CLIVER_TEST" \
  "-exec jq -r '.agent_cli_version // empty' {} +)\"; then" "-exec false {} +)\"; then" \
  "$CLIVER_TEST" "FAIL: the census parsed every committed manifest"

# ── 17. of agent update writing into a null map ──
assert_go_red "of agent update writing into a null map" "$VERSIONS" \
  $'err != nil || entries == nil {\n\t\t\treturn fmt.Errorf("meta.%s is not an object keyed by agent (fix it' \
  $'err != nil {\n\t\t\treturn fmt.Errorf("meta.%s is not an object keyed by agent (fix it' \
  '^TestAgentUpdateRefusesAnUnreadableMap$' \
  '--- FAIL: TestAgentUpdateRefusesAnUnreadableMap/"release_sources":_null' 'assignment to entry in nil map'

# ── 18. "meta": null read as an empty meta ──
NULL_AND_ABSENT='^TestValidateCatalogMetaNullAndAbsent$'
assert_go_red "of validate reading a null meta as an empty one" "$VERSIONS" \
  'json.Unmarshal(raw, &meta); err != nil || meta == nil {' 'json.Unmarshal(raw, &meta); err != nil {' \
  "$NULL_AND_ABSENT" "--- FAIL: TestValidateCatalogMetaNullAndAbsent/null"

# ── 19. an absent meta read as malformed ──
assert_go_red "of validate reading an absent meta as malformed" "$VERSIONS" \
  $'\tif len(raw) == 0 {\n\t\treturn\n\t}\n' $'\tif false {\n\t\treturn\n\t}\n' \
  "$NULL_AND_ABSENT" "--- FAIL: TestValidateCatalogMetaNullAndAbsent/absent" "an absent meta is a finding"

# ── 20. of agent update reading adapters.json after its catalog write ──
CAP_LOAD=$'\tcapModel, err := loadAdapterModelForEdit(*repoRoot, capEdit)\n\tif err != nil {\n\t\tfmt.Fprintf(stderr, "of agent update: capability model: %v\\n", err)\n\t\treturn exitUsage\n\t}\n'
CATALOG_WRITE=$'\tif err := writeVersionMeta(*repoRoot, *id, versionEdit); err != nil {\n\t\tfmt.Fprintf(stderr, "of agent update: %v\\n", err)\n\t\treturn exitFail\n\t}\n'
assert_go_red "of agent update reading adapters.json after its catalog write" "$WRITE" \
  "$CAP_LOAD$CATALOG_WRITE" "$CATALOG_WRITE$CAP_LOAD" \
  '^TestAgentUpdateReadsTheCapabilityModelBeforeWriting$' \
  "--- FAIL: TestAgentUpdateReadsTheCapabilityModelBeforeWriting/--verified-version_and_--maturity" \
  "a refused update rewrote the catalog"

# ── 21. the preflight trigger losing versions.go ──
# Through mutate.sh directly: assert_sh_red runs a test file, and this runs
# this file's own --trigger-only mode.
out="$(cd "$REPO_ROOT" && "$MUTATE_SH" tools/preflight.sh \
  'cmd/of/(versions|versions_test|write)\.go$' 'cmd/of/(versions_test|write)\.go$' \
  bash -c "bash tools/lib/$NAME""_test.sh --trigger-only 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
judge "the preflight trigger losing versions.go" "$rc" "$out" "FAIL:" \
  "FAIL: preflight-trigger: the cli-version gate does NOT fire on $VERSIONS"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
