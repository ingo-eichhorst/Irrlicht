#!/usr/bin/env bash
# pr-merge-candidates-mutations_test.sh — the committed mutation fixtures for
# tools/pr-merge-candidates.sh (#2128).
#
# WHY THIS FILE EXISTS. The issue's acceptance criterion is that each check is
# SEEN red: mutate it out and its fixture must fail. A row in
# tools/lib/pr-merge-candidates_test.sh that stays green when the rule it names
# is deleted proves nothing about that rule — the other rules, or a skip
# upstream of it, would be what kept it green. Each row below deletes or
# neutralises ONE rule through tools/mutate.sh and requires the lock test to
# fail with the message of the fixture row built to isolate that rule.
#
# Every row drives the real tools/mutate.sh (stale-anchor and ambiguous-anchor
# refusal, byte-for-byte restore, never touching git state) through
# tools/lib/mutation-assert.sh's assert_mutation_is_red.
set -uo pipefail

DIR=$(cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(cd "$DIR/../.." && pwd)
# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
MUTATE_SH=$REPO_ROOT/tools/mutate.sh
# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
LOCK_TEST=tools/lib/pr-merge-candidates_test.sh
# shellcheck source=tools/lib/mutation-assert.sh
. "$DIR/mutation-assert.sh"

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo 'pr-merge-candidates-mutations: CANNOT RUN — worktree is dirty' >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then exit 1; fi
  exit 0
fi

# The lock test's live-repository check says nothing about a mutated rule and
# costs API calls on every row; the stub cases are what these rows grade.
export PRM_TEST_OFFLINE=1

S=tools/pr-merge-candidates.sh
fails=0

# ── Own PRs and --pr (owner decision 2026-12-25) ────────────────────────────
assert_mutation_is_red 'the daily pass taking own PRs back is caught' "$S" \
  '  if [[ -z "$only" ]]; then' \
  '  if false; then' \
  'daily pass — wanted'

assert_mutation_is_red 'leaving an own PR out of --pr too is caught' "$S" \
  '  if [[ -z "$only" ]]; then' \
  '  if true; then' \
  '#104 trusted and clean'

assert_mutation_is_red 'leaving outside contributions out of the daily pass is caught' "$S" \
  $'  if login_tier($collab) == "trusted" then\n    { number,' \
  $'  if login_tier($collab) != "dependabot" then\n    { number,' \
  'daily pass — a dependabot or external PR is decided differently'

assert_mutation_is_red 'a reason that hands an own PR to the steward is caught' "$S" \
  '      reasons: ["own-work"], decision: "skip", sensitive_hits: [], marker: null }' \
  '      reasons: ["own-work", "ci-failed:other"], decision: "skip", sensitive_hits: [], marker: null }' \
  'daily pass — wanted'

assert_mutation_is_red '--pr judging a different PR is caught' "$S" \
  $'    jq --argjson n "$only" \'[.[] | select(.number == $n)]\' "$TMP/prs.json" >"$TMP/one.json" || exit 2' \
  $'    jq --argjson n "$only" \'[.[0]]\' "$TMP/prs.json" >"$TMP/one.json" || exit 2' \
  '#104 trusted and clean alone'

assert_mutation_is_red 'answering for a PR that is not open is caught' "$S" \
  '    if [[ "$COUNT" -ne 1 ]]; then' \
  '    if false; then' \
  'a --pr number that is not open'

# ── Skip rules (draft, CI, mergeability, already handled) ───────────────────
assert_mutation_is_red 'dropping the draft rule is caught' "$S" \
  '(if .isDraft == false then [] else ["draft"] end)' \
  '([])' \
  '#101 draft'

assert_mutation_is_red 'dropping the CI-pending rule is caught' "$S" \
  '  + [ $checks[] | select(check_state == "pending") | "ci-pending:\(shown_check($required))" ]' \
  '  + []' \
  '#102 CI pending'

assert_mutation_is_red 'dropping the CI-failed rule is caught' "$S" \
  '  + [ $checks[] | select(check_state == "failed" and (advisory($advisory) | not)) | "ci-failed:\(shown_check($required))" ];' \
  '  + [];' \
  '#103 CI failed'

assert_mutation_is_red 'accepting a required check that never reported is caught' "$S" \
  '      | if ($m | length) == 0 then "ci-missing:\($r)"' \
  '      | if ($m | length) == 0 then empty' \
  '#126 required check never reported'

assert_mutation_is_red 'dropping the CLEAN requirement is caught' "$S" \
  '  if .mergeable == "MERGEABLE" and .mergeStateStatus == "CLEAN" then []' \
  '  if true then []' \
  '#115 not CLEAN alone'

# ── Advisory checks (owner decision 2026-12-01) ─────────────────────────────
assert_mutation_is_red 'refusing UNSTABLE with only an advisory check red is caught' "$S" \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '  elif false then []' \
  '#151 UNSTABLE, CodeScene red'

assert_mutation_is_red 'accepting UNSTABLE without an advisory check red is caught' "$S" \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and checks_whole($max_checks) then []' \
  '#153 UNSTABLE, no advisory red'

assert_mutation_is_red 'letting an advisory failure excuse any merge state is caught' "$S" \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '  elif .mergeable == "MERGEABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '#155 advisory red, BEHIND'

assert_mutation_is_red 'excusing UNSTABLE on a mergeable other than MERGEABLE is caught' "$S" \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '  elif .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '#158 advisory red, CONFLICTING'

# gh reads at most 100 checks per PR (PRM_MAX_CHECKS), so a list of 100 may
# hide a red check past the cut and must excuse nothing.
assert_mutation_is_red 'excusing UNSTABLE on a check list gh may have cut is caught' "$S" \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []' \
  '  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) then []' \
  '#157 advisory red, 100 checks'

assert_mutation_is_red 'treating exactly 100 checks as a whole list is caught' "$S" \
  'def checks_whole($max_checks): ((.statusCheckRollup // []) | length) < $max_checks;' \
  'def checks_whole($max_checks): ((.statusCheckRollup // []) | length) <= $max_checks;' \
  '#157 advisory red, 100 checks'

assert_mutation_is_red 'raising the check cap past gh'"'"'s page is caught' "$S" \
  'PRM_MAX_CHECKS=100' \
  'PRM_MAX_CHECKS=101' \
  '#157 advisory red, 100 checks'

assert_mutation_is_red 'lowering the check cap below gh'"'"'s page is caught' "$S" \
  'PRM_MAX_CHECKS=100' \
  'PRM_MAX_CHECKS=99' \
  '#160 advisory red, 99 checks'

assert_mutation_is_red 'letting a pending advisory check through is caught' "$S" \
  '  + [ $checks[] | select(check_state == "pending") | "ci-pending:\(shown_check($required))" ]' \
  '  + [ $checks[] | select(check_state == "pending" and (advisory($advisory) | not)) | "ci-pending:\(shown_check($required))" ]' \
  '#159 advisory red, advisory pending'

assert_mutation_is_red 'excusing every non-required failure is caught' "$S" \
  '  + [ $checks[] | select(check_state == "failed" and (advisory($advisory) | not)) | "ci-failed:\(shown_check($required))" ];' \
  '  + [ $checks[] | select(check_state == "failed" and (check_name as $n | $required | any(. == $n))) | "ci-failed:\(shown_check($required))" ];' \
  '#154 advisory red, swift-test red'

assert_mutation_is_red 'matching an advisory name as a prefix is caught' "$S" \
  'def advisory($advisory): check_name as $n | $advisory | any(. == $n);' \
  'def advisory($advisory): check_name as $n | $advisory | any(. as $a | $n | startswith($a));' \
  '#156 red look-alike of an advisory'

assert_mutation_is_red 'dropping CodeScene from the advisory list is caught' "$S" \
  $'PRM_ADVISORY_CHECKS=\'["ars-gate","CodeScene Code Health Review (main)"]\'' \
  $'PRM_ADVISORY_CHECKS=\'["ars-gate"]\'' \
  '#151 UNSTABLE, CodeScene red'

assert_mutation_is_red 'dropping ars-gate from the advisory list is caught' "$S" \
  $'PRM_ADVISORY_CHECKS=\'["ars-gate","CodeScene Code Health Review (main)"]\'' \
  $'PRM_ADVISORY_CHECKS=\'["CodeScene Code Health Review (main)"]\'' \
  '#152 UNSTABLE, ars-gate red'

assert_mutation_is_red 'dropping the required/advisory overlap refusal is caught' "$S" \
  $'  \'[$a[] | select(. as $x | $r | index($x))] | length == 0\' >/dev/null 2>&1; then' \
  $'  \'true\' >/dev/null 2>&1; then' \
  'a required check listed as advisory'

assert_mutation_is_red 'dropping the handled-at-this-SHA skip is caught' "$S" \
  $'  if [[ "$(jq -r \'.sha // ""\' "$TMP/marker.json")" = "$head_sha" ]]; then' \
  '  if false; then' \
  '#109 handled at the same SHA'

assert_mutation_is_red 'counting a marker from anyone, not only collaborators, is caught' "$S" \
  '  [ .[] | select((.user.login // "") as $u | $collab | any(. == $u))' \
  '  [ .[]' \
  '#112 forged marker'

# ── Tiers ───────────────────────────────────────────────────────────────────
assert_mutation_is_red 'trusting a non-collaborator is caught' "$S" \
  '    elif .author.is_bot != true and .isCrossRepository == false and ($collab | any(. == $u)) then "trusted"' \
  '    elif .author.is_bot != true and .isCrossRepository == false then "trusted"' \
  '#130 non-collaborator, head in repo'

assert_mutation_is_red 'trusting a collaborator whose head is in a fork is caught' "$S" \
  '    elif .author.is_bot != true and .isCrossRepository == false and ($collab | any(. == $u)) then "trusted"' \
  '    elif .author.is_bot != true and ($collab | any(. == $u)) then "trusted"' \
  '#114 collaborator from a fork'

assert_mutation_is_red 'letting an external PR through without the external-author hold is caught' "$S" \
  '  | ( (if $tier == "external" then ["external-author"] else [] end)' \
  '  | ( ([])' \
  '#107 external author'

assert_mutation_is_red 'accepting an unverified dependabot commit is caught' "$S" \
  '   + [ $commits[] | select(.commit.verification.verified != true) | "dependabot-unverified-commit" ]' \
  '   + []' \
  '#121 dependabot unverified commit'

assert_mutation_is_red 'accepting a non-dependabot commit on a dependabot PR is caught' "$S" \
  $'   + [ $commits[] | select((.author.login // "") != "dependabot[bot]") | "dependabot-foreign-commit" ]' \
  '   + []' \
  '#128 dependabot with a merge commit'

assert_mutation_is_red 'ignoring update-type semver-major is caught' "$S" \
  '        | if $d.update == "version-update:semver-major" then "dependabot-major:\($d.name | safe)"' \
  '        | if false then "dependabot-major:\($d.name | safe)"' \
  '#106 dependabot major'

assert_mutation_is_red 'ignoring a major change in the from/to fallback is caught' "$S" \
  '              elif $changed then "dependabot-major:\($d.name | safe)"' \
  '              elif false then "dependabot-major:\($d.name | safe)"' \
  '#124 dependabot from/to major'

# ── Holds ───────────────────────────────────────────────────────────────────
# Owner decision 2026-12-22: a sensitive location is reported, never held.
assert_mutation_is_red 'holding a PR for its location again is caught' "$S" \
  '      + [ $hits[] | select(holding_hit) | "sensitive:\(.rule)" ] | unique ) as $hold' \
  '      + [ $hits[] | "sensitive:\(.rule)" ] | unique ) as $hold' \
  '#108 sensitive path — '

assert_mutation_is_red 'letting suspicious content through with the locations is caught' "$S" \
  '      + [ $hits[] | select(holding_hit) | "sensitive:\(.rule)" ] | unique ) as $hold' \
  '      | unique ) as $hold' \
  '#120 hidden content'

assert_mutation_is_red 'counting an unreadable binary as a mere location is caught' "$S" \
  '"tools", "install-path", "release", "git-metadata"];' \
  '"tools", "install-path", "release", "git-metadata", "binary"];' \
  '#131 every remaining path rule — '

assert_mutation_is_red 'dropping the .github/ path rule is caught' "$S" \
  '  {rule: "github",             re: "^\\.github/"},' \
  '' \
  '#108 sensitive path hit'

assert_mutation_is_red 'dropping the tools/ path rule is caught' "$S" \
  '  {rule: "tools",              re: "^tools/"},' \
  '' \
  '#127 tools/ path hit'

assert_mutation_is_red 'dropping the unusual-path rule is caught' "$S" \
  '  if ($p | safe) == "<unusual>" then [{rule: "unusual-path", path: "<unusual>"}]' \
  '  if false then [{rule: "unusual-path", path: "<unusual>"}]' \
  '#116 unusual file name'

assert_mutation_is_red 'dropping the opaque-file rule is caught' "$S" \
  '       then [{rule: "opaque", path: ($f | safe)}] else [] end)' \
  '       then [] else [] end)' \
  '#119 opaque and large files'

assert_mutation_is_red 'dropping the large-file rule is caught' "$S" \
  '         elif ($blob.size // 0) > $max_bytes then [{rule: "large-file", path: ($f | safe)}]' \
  '         elif false then [{rule: "large-file", path: ($f | safe)}]' \
  '#119 opaque and large files'

assert_mutation_is_red 'dropping the not-in-tree rule is caught' "$S" \
  '       | if $blob == null then [{rule: "not-in-tree", path: ($f | safe)}]' \
  '       | if $blob == null then []' \
  '#129 truncated tree, missing blob'

assert_mutation_is_red 'dropping the truncated-tree rule is caught' "$S" \
  '      + (if $tree.truncated != false then ["tree-truncated"] else [] end)' \
  '      + []' \
  '#129 truncated tree, missing blob'

assert_mutation_is_red 'dropping the base64-blob rule is caught' "$S" \
  '  + (if any(lines("+")[]; test("[A-Za-z0-9+/_-]{200,}")) then [{rule: "base64-blob", path: ($f | safe)}] else [] end)' \
  '  + []' \
  '#120 hidden content'

assert_mutation_is_red 'dropping hidden-unicode in added lines is caught' "$S" \
  '  + (if any(lines("+")[]; hidden_unicode) then [{rule: "hidden-unicode", path: ($f | safe)}] else [] end)' \
  '  + []' \
  '#120 hidden content'

assert_mutation_is_red 'dropping hidden-unicode in the title/body is caught' "$S" \
  '      + (if (($pr.title // "") + "\n" + ($pr.body // "")) | hidden_unicode then ["hidden-unicode-in-description"] else [] end)' \
  '      + []' \
  '#120 hidden content'

assert_mutation_is_red 'dropping the go.mod new-module rule is caught' "$S" \
  '      | {rule: "new-dependency", path: "\($f | safe):\(. | safe)"} ]' \
  '      | empty ]' \
  '#117 go.mod new module and replace'

assert_mutation_is_red 'dropping the go.mod directive rule is caught' "$S" \
  '  + (if any($add[]; .kind == "other") then [{rule: "go-mod-directive", path: ($f | safe)}] else [] end);' \
  '  + [];' \
  '#117 go.mod new module and replace'

assert_mutation_is_red 'dropping the package.json new-key rule is caught' "$S" \
  '      | if (.key as $k | $removed_keys | any(. == $k) | not) then {rule: "package-json-new-key", path: "\($f | safe):\(.key | safe)"}' \
  '      | if false then {rule: "package-json-new-key", path: "\($f | safe):\(.key | safe)"}' \
  '#118 package.json script and new key'

assert_mutation_is_red 'dropping the package.json value rule is caught' "$S" \
  '        elif (.val | test("^[~^]?(>=|<=|>|<|=)?v?[0-9][0-9A-Za-z.+-]*$") | not) then {rule: "package-json-value", path: "\($f | safe):\(.key | safe)"}' \
  '        elif false then {rule: "package-json-value", path: "\($f | safe):\(.key | safe)"}' \
  '#118 package.json script and new key'

assert_mutation_is_red 'dropping the package.json structure rule is caught' "$S" \
  '  + (if any($add[]; .kind == "other") then [{rule: "package-json-structure", path: ($f | safe)}] else [] end);' \
  '  + [];' \
  '#118 package.json script and new key'

assert_mutation_is_red 'dropping the needs-human label cap is caught' "$S" \
  '      + (if ($pr.labels // []) | any(.name == $hold_label) then ["needs-human-label"] else [] end)' \
  '      + []' \
  '#110 re-pushed after a hold'

assert_mutation_is_red 'dropping the incomplete-file-list hold is caught' "$S" \
  '         elif ($files | length) != ($pr.changedFiles // -1) then ["file-list-incomplete"] else [] end)' \
  '         else [] end)' \
  '#122 file list incomplete'

# ── Plumbing: pagination, exit status, refusals, read-only ──────────────────
assert_mutation_is_red 'reading only the first page of a paginated answer is caught' "$S" \
  $'    jq -e -s \'if length > 0 and all(.[]; type == "array") then add else error("not a JSON array") end\' \\' \
  $'    jq -e -s \'if length > 0 and all(.[]; type == "array") then .[0] else error("not a JSON array") end\' \\' \
  '#104 trusted and clean'

assert_mutation_is_red 'exiting 0 when nothing is actionable is caught' "$S" \
  $'  exit 0\nfi\nexit 1' \
  $'  exit 0\nfi\nexit 0' \
  'quiet world'

# Exit 0 starts the Factory gate's agent, so it follows needs_agent: a review
# PR or an external-author hold, never a hold the skill writes without reading.
assert_mutation_is_red 'starting an agent for a hold that needs no review is caught' "$S" \
  '        needs_agent: (map(select(.decision == "review" or (.decision == "hold" and any(.reasons[]; . == "external-author")))) | length),' \
  '        needs_agent: (map(select(.decision != "skip")) | length),' \
  '#116 unusual file name alone'

assert_mutation_is_red 'starting no agent for an external-author hold is caught' "$S" \
  '        needs_agent: (map(select(.decision == "review" or (.decision == "hold" and any(.reasons[]; . == "external-author")))) | length),' \
  '        needs_agent: (map(select(.decision == "review")) | length),' \
  '#107 external author alone'

assert_mutation_is_red 'exiting on actionable instead of needs_agent is caught' "$S" \
  'count_of .needs_agent "$TMP/out.json"' \
  'count_of .actionable "$TMP/out.json"' \
  '#110 re-pushed after a hold alone'

assert_mutation_is_red 'ignoring a failed gh call is caught' "$S" \
  $'  if [[ "$rc" -ne 0 ]]; then\n    echo "pr-merge-candidates: could not read' \
  $'  if false; then\n    echo "pr-merge-candidates: could not read' \
  '#147 tree API error'

assert_mutation_is_red 'taking a count jq did not give for zero is caught' "$S" \
  $'    \'\' | *[!0-9]*)\n      echo "REFUSE: pr-merge-candidates — jq gave no number' \
  $'    never)\n      echo "REFUSE: pr-merge-candidates — jq gave no number' \
  'no count for prs.json'

assert_mutation_is_red 'accepting non-JSON from gh is caught' "$S" \
  $'  if [[ "$?" -ne 0 ]]; then\n    echo "pr-merge-candidates: gh answered' \
  $'  if false; then\n    echo "pr-merge-candidates: gh answered' \
  'non-JSON from'

assert_mutation_is_red 'a gh write outside gh_get is caught' "$S" \
  ': >"$TMP/results.jsonl"' \
  $': >"$TMP/results.jsonl"\ngh pr merge 1 --squash >/dev/null 2>&1 || true' \
  'runs gh outside gh_get'

assert_mutation_is_red 'dropping the write-flag guard in gh_get is caught' "$S" \
  '      -X | --method | --method=* | -X* | -f | -F | --field | --field=* | --raw-field | --raw-field=* | --input | --input=*)' \
  '      --never-matches-anything)' \
  'gh_get did not refuse'

assert_mutation_is_red 'letting gh_get run any subcommand is caught' "$S" \
  $'    \'pr list\' | \'api \'*) ;;' \
  '    *) ;;' \
  'gh_get did not refuse'

# ── Rows added after review of #2129 ─────────────────────────────────────────
assert_mutation_is_red 'printing every check name again is caught' "$S" \
  'def shown_check($required): check_name as $n | if ($required | any(. == $n)) then $n else "other" end;' \
  'def shown_check($required): check_name as $n | $n;' \
  '#143 check name is injection text'

assert_mutation_is_red 'anchoring safe with ^ and $ again is caught' "$S" \
  'def safe: if type == "string" and test("\\A[A-Za-z0-9._/@+:-]{1,200}\\z") then . else "<unusual>" end;' \
  'def safe: if type == "string" and test("^[A-Za-z0-9._/@+:-]{1,200}$") then . else "<unusual>" end;' \
  '#149 file name ending in a newline'

assert_mutation_is_red 'narrowing hidden_unicode back to zero-width only is caught' "$S" \
  '  test("[\u00ad\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff\ufe00-\ufe0e]|[\udb40\udc00-\udb40\udc7f]|[\udb40\udd00-\udb40\uddef]|[\ufe00-\ufe0f]{2,}");' \
  '  test("[\u200b-\u200d\u2060\ufeff\u202a-\u202e\u2066-\u2069]");' \
  '#144 tag characters and LRM'

# Each path rule ending in a comma can be deleted outright and the array still
# parses; #131 holds one file per rule and pins the exact hits.
for rule in \
  '  {rule: "agent-config",       re: "(^|/)\\.(claude|pi|codex|cursor|gemini|opencode)/"},' \
  '  {rule: "agent-config",       re: "(^|/)\\.mcp\\.json$"},' \
  '  {rule: "agent-instructions", re: "(^|/)(AGENTS|CLAUDE)(\\.local)?\\.md$"},' \
  '  {rule: "package-manager-config", re: "(^|/)\\.(npmrc|yarnrc|yarnrc\\.yml)$"},' \
  '  {rule: "install-path",       re: "^site/(install\\.sh|relay\\.sh|appcast\\.xml)$"},' \
  '  {rule: "release",            re: "^version\\.json$"},' \
  '  {rule: "git-metadata",       re: "(^|/)\\.git(attributes|modules)$"},' \
  '  {rule: "binary",             re: "\\.(exe|dll|so|dylib|a|o|bin|jar|war|class|pyc|wasm|node|zip|tar|gz|tgz|bz2|xz|7z|rar|dmg|pkg|deb|rpm|whl|apk|ipa)$"},'; do
  assert_mutation_is_red "dropping path rule ${rule#*re: } is caught" "$S" "$rule" '' '#131 every'
done

# The last entry has no trailing comma, so it is neutralised, not deleted.
assert_mutation_is_red 'dropping the minified rule is caught' "$S" \
  '  {rule: "minified",           re: "\\.min\\.(js|mjs|cjs|css)$"}' \
  '  {rule: "minified",           re: "\\A\\z"}' \
  '#131 every'

assert_mutation_is_red 'matching paths case-sensitively is caught' "$S" \
  '  else [ path_rules[] | select(.re as $re | $p | test($re; "i")) | {rule, path: $p} ] end;' \
  '  else [ path_rules[] | select(.re as $re | $p | test($re)) | {rule, path: $p} ] end;' \
  '#131 every'

assert_mutation_is_red 'ignoring a renamed file'"'"'s previous name is caught' "$S" \
  '(if .previous_filename then path_hits(.previous_filename) else [] end)' \
  '[]' \
  '#132 renamed out of .github/ hit'

assert_mutation_is_red 'reading a pure rename as opaque is caught' "$S" \
  '  | (if (.patch == null) and .status != "removed" and ((.status == "renamed" and .changes == 0) | not)' \
  '  | (if (.patch == null) and .status != "removed"' \
  '#132 renamed out of .github/'

assert_mutation_is_red 'dropping the too-many-files hold is caught' "$S" \
  '      + (if ($pr.changedFiles // 0) > $max_files then ["too-many-files"]' \
  '      + (if false then ["too-many-files"]' \
  '#133 more files than the API returns'

assert_mutation_is_red 'letting dependabot touch a non-manifest file is caught' "$S" \
  '   + [ $files[] | select(.filename | test(manifest_re) | not) | "dependabot-non-manifest-file" ])' \
  '   + [])' \
  '#134 dependabot non-manifest file'

assert_mutation_is_red 'accepting a dependabot PR with no commits is caught' "$S" \
  '  ((if ($commits | length) == 0 then ["dependabot-no-commits"] else [] end)' \
  '  (([])' \
  '#135 dependabot with no commits'

assert_mutation_is_red 'accepting a commit without dependabot metadata is caught' "$S" \
  '    | if ($deps | length) == 0 then "dependabot-metadata-missing"' \
  '    | if false then "dependabot-metadata-missing"' \
  '#136 dependabot metadata missing'

assert_mutation_is_red 'guessing a version for a multi-dependency commit is caught' "$S" \
  '          else "dependabot-major-unknown:\($d.name | safe)" end' \
  '          else empty end' \
  '#137 dependabot two deps, no type'

assert_mutation_is_red 'accepting a SKIPPED required check is caught' "$S" \
  '        else "ci-required-not-success:\($r)" end ]' \
  '        else empty end ]' \
  '#138 required check SKIPPED'

assert_mutation_is_red 'passing every commit status is caught' "$S" \
  '    (if .state == "SUCCESS" then "pass"' \
  '    (if true then "pass"' \
  '#139 commit status FAILURE'

assert_mutation_is_red 'reading a pending commit status as failed is caught' "$S" \
  '     elif .state == "PENDING" or .state == "EXPECTED" then "pending"' \
  '     elif false then "pending"' \
  '#140 commit status PENDING'

assert_mutation_is_red 'trusting the dependabot login without is_bot is caught' "$S" \
  '  | if $u == "app/dependabot" and .author.is_bot == true then "dependabot"' \
  '  | if $u == "app/dependabot" then "dependabot"' \
  '#141 dependabot login without is_bot'

assert_mutation_is_red 'trusting a collaborator login flagged as a bot is caught' "$S" \
  '    elif .author.is_bot != true and .isCrossRepository == false and ($collab | any(. == $u)) then "trusted"' \
  '    elif .isCrossRepository == false and ($collab | any(. == $u)) then "trusted"' \
  '#142 collaborator login with is_bot'

assert_mutation_is_red 'refusing the whole run on one PR'"'"'s read failure is caught' "$S" \
  $'    unreadable files\n    continue' \
  '    exit 2' \
  'the fixture world must exit 0'

# The stub returns only the fields `pr list --json` asks for, as gh does, so
# dropping one from the script's list is visible. `labels` carries the kill
# switch.
assert_mutation_is_red 'not asking gh for labels is caught' "$S" \
  "PRM_PR_FIELDS='number,isDraft,headRefOid,author,isCrossRepository,mergeable,mergeStateStatus,labels,changedFiles,statusCheckRollup,title,body'" \
  "PRM_PR_FIELDS='number,isDraft,headRefOid,author,isCrossRepository,mergeable,mergeStateStatus,changedFiles,statusCheckRollup,title,body'" \
  '#110 re-pushed after a hold'

# The hygiene check itself: put the PR title where the author login goes.
assert_mutation_is_red 'printing a PR title is caught by the hygiene check' "$S" \
  '  | { number, head_sha: .headRefOid, author: (.author.login // "" | safe),' \
  '  | { number, head_sha: .headRefOid, author: .title,' \
  'output hygiene'

# Every skill directory here is `ir:<name>`. Without `:` in the safe set the
# skill path reads as <unusual> and the agent-config rule never names it.
assert_mutation_is_red 'dropping : from the safe set is caught' "$S" \
  'def safe: if type == "string" and test("\\A[A-Za-z0-9._/@+:-]{1,200}\\z") then . else "<unusual>" end;' \
  'def safe: if type == "string" and test("\\A[A-Za-z0-9._/@+-]{1,200}\\z") then . else "<unusual>" end;' \
  '#150 a skill file (ir:<name>)'

if [[ $fails -gt 0 ]]; then
  echo "pr-merge-candidates-mutations: $fails FAILED"
  exit 1
fi
echo 'pr-merge-candidates-mutations: ALL PASS'
