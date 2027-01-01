#!/usr/bin/env bash
# pr-merge-candidates.sh — classify every open pull request as `review`,
# `hold` or `skip` for the ir:pr-merge skill (#2128), deterministically and
# without an LLM.
#
# WHY THIS EXISTS. The repository is public, so everything inside a PR is
# attacker-controlled: title, body, comments, commit messages, branch name,
# diff and file names. The 2026 "Comment and Control" attacks made merge and
# review agents leak their credentials through nothing more than a PR title.
# ir:pr-merge therefore splits the decision in two. This script decides
# whether a PR MAY merge, from fields an attacker cannot talk their way
# past: draft flag, mergeability, check results, who wrote it, which paths it
# touches. The skill's LLM review can only veto a `review` PR, never promote a
# `hold` or a `skip`. Two callers use this one script: the skill's first step
# and Factory's daily gate, which starts the agent only when this exits 0.
#
# WHOSE PRs. The daily pass is for dependabot and for outside contributions.
# A PR by a push collaborator is our own work: without an argument it is
# `skip` with the one reason `own-work`, and nothing more is read about it
# (owner decision 2026-12-25; until then the pass also merged, held and
# repaired own PRs, and agents kept theirs in draft to stay out of its way).
# The session that did the work checks it instead, right after the work, with
# `--pr <N>`, which applies every rule below to that one PR.
#
# READ-ONLY BY CONSTRUCTION. Every gh call goes through gh_get, which refuses
# anything but `gh pr list` and `gh api` GETs (no -X/--method, no -f/-F/
# --field/--raw-field/--input, which would turn `gh api` into a POST). The
# script never checks out, fetches or runs PR code (the one script it runs,
# tools/lib/local-preflight-verify.sh, is this checkout's own), and never prints a PR's
# title, body or branch name: every string it emits is an enum, a SHA, a
# number, or a path/name that passed the `safe` character filter below.
# tools/lib/pr-merge-candidates_test.sh asserts all three against a stub gh
# that logs every call.
#
# Usage:
#   tools/pr-merge-candidates.sh            # the daily pass; JSON on stdout
#   tools/pr-merge-candidates.sh --pr <N>   # one open PR, own ones included
#   tools/pr-merge-candidates.sh --pr all   # every open PR, own ones included
#   GH_REPO=owner/name tools/pr-merge-candidates.sh
#
# Output (stdout, only when the exit status is 0 or 1):
#   {"actionable": N, "needs_agent": N,
#    "prs": [{"number", "head_sha", "author", "tier", "decision",
#             "reasons": [...], "sensitive_hits": [{"rule","path"}],
#             "marker": {"comment_id","sha","verdict"} | null}]}
#
#   tier      trusted | dependabot | external
#   decision  review  eligible for the LLM review, and may merge if it is clean
#             hold    suspicious by a deterministic rule; needs a human and is
#                     never merged
#             skip    nothing to do now (draft, a check not green other than
#                     a red advisory one, not mergeable, already decided at
#                     this head SHA, or our own work on the daily pass)
#
# Mergeable means MERGEABLE and either CLEAN, or UNSTABLE while at least one
# advisory check (PRM_ADVISORY_CHECKS) is red and gh returned fewer than
# PRM_MAX_CHECKS checks, so the list is known to be whole. GitHub's GraphQL
# MergeStateStatus defines CLEAN as "Mergeable and passing commit status" and
# UNSTABLE as "Mergeable with non-passing commit status" (read 2026-12-12 with
# gh api graphql -f query='{ __type(name:"MergeStateStatus"){ enumValues{ name
# description } } }'), so a red advisory check can never leave a PR CLEAN.
# Every check on neither list must still be green.
#   actionable = the number of PRs whose decision is `review` or `hold`.
#   needs_agent = the number of those the skill's LLM must read (its step 2):
#              every `review` PR, and every `hold` whose reasons include
#              `external-author`. Any other hold is a label and a marker
#              written from this JSON alone, which needs no model.
#
# Exit codes:
#   0  at least one PR needs the agent (needs_agent > 0)
#   1  no PR needs the agent (the JSON is still printed, and may still list
#      `hold` PRs: a run started for another PR holds them too)
#   2  REFUSAL — could not look: one of the two global reads (the collaborator
#      list, the open-PR list) failed or was not the JSON shape asked for, the
#      collaborator list came back empty, the open-PR list may be truncated,
#      the PR `--pr` names is not open, or jq gave no number for a count.
#      Nothing is printed on stdout, so "could not look" never reads as
#      "nothing to do" (AGENTS.md: "A verification mechanism must fail loudly
#      when it cannot run"). A failed read of ONE PR is not a refusal; see
#      unreadable() below.
#
# The Factory gate maps these as: 0 → `factory task run <task>`, 1 → exit 0
# without starting an agent, 2 → fail the gate so the owner sees it.
#
# Requires bash (3.2 is enough: no associative arrays, no mapfile) and jq.
set -uo pipefail

# ── Rule tables ──────────────────────────────────────────────────────────────
# Named once here. tools/lib/pr-merge-candidates-mutations_test.sh anchors on
# several of these lines, so a change to one is a change to a tested rule.

# The ruleset "Protect Main" (id 15993081) requires exactly these two checks,
# read with `gh api repos/ingo-eichhorst/Irrlicht/rulesets/15993081` on
# 2026-11-08 and again on 2026-12-01. They must be present at all; a PR whose
# required check never reported is not green, it is unknown.
PRM_REQUIRED_CHECKS='["go-test","build-test"]'
# The checks AGENTS.md and docs/ci-gates.md call advisory, not a merge gate,
# and that ruleset does not require. Today that is one: the ARS architecture
# gate. The owner decided on 2026-12-01 that a PR whose only red checks are
# advisory may merge. Matched by the whole name, so a look-alike is an ordinary
# check. A pending advisory check still waits. Every check on NEITHER list must
# be green, CodeQL and the Swift and web tests included. A name on both lists
# is a refusal.
# CodeScene's app check was on this list until 2027-01-01 (#2364). If the app
# ever posts it again, a red one is an ordinary red check and the PR waits
# (row #166).
PRM_ADVISORY_CHECKS='["ars-gate"]'
# The macOS jobs CI skips when a `local-preflight` status covers them
# (#2264, docs/ci-gates.md). A trusted PR's skip of one counts only once
# tools/lib/local-preflight-verify.sh confirms the status; these names are
# printed in `ci-skipped-unverified:<job>`, and come from here, never from
# the PR.
PRM_MACOS_JOBS='["go-test","swift-build","swift-test"]'
PRM_HOLD_LABEL='needs-human'
PRM_LIST_LIMIT=500
# gh pr list asks for statusCheckRollup as contexts(first:100) and exports the
# nodes without pageInfo (gh v2.97.0, read 2026-12-12: api/query_builder.go
# StatusCheckRollupGraphQLWithoutCountByState, api/export_pr.go ExportData), so
# a PR showing 100 checks may have more that this script never sees. Such a
# list excuses no UNSTABLE: a red check past the 100th would be invisible.
PRM_MAX_CHECKS=100
# GitHub's pulls/N/files API returns at most 3000 files.
PRM_MAX_FILES=3000
PRM_MAX_FILE_BYTES=1048576
PRM_PR_FIELDS='number,isDraft,headRefOid,author,isCrossRepository,mergeable,mergeStateStatus,labels,changedFiles,statusCheckRollup,title,body'

usage() {
  sed -n '2,/^set -uo pipefail$/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

# The PR to classify: a number, `all`, or empty for the daily pass.
only=''
case "${1:-}" in
  -h | --help) usage; exit 0 ;;
  '') ;;
  --pr)
    only=${2:-}
    case "$only" in
      all) ;;
      '' | 0* | *[!0-9]*) echo "REFUSE: pr-merge-candidates — --pr wants an open PR number, or 'all'" >&2; exit 2 ;;
      *) ;; # a PR number
    esac
    [[ "$#" -le 2 ]] || { echo "REFUSE: pr-merge-candidates — --pr takes one PR at a time" >&2; exit 2; }
    ;;
  *) echo "REFUSE: pr-merge-candidates — unknown argument '$1' (try --help)" >&2; exit 2 ;;
esac

command -v jq >/dev/null 2>&1 || { echo "REFUSE: pr-merge-candidates — jq is not on PATH" >&2; exit 2; }
command -v gh >/dev/null 2>&1 || { echo "REFUSE: pr-merge-candidates — gh is not on PATH" >&2; exit 2; }

TMP=$(mktemp -d "${TMPDIR:-/tmp}/pr-merge-candidates.XXXXXX") ||
  { echo "REFUSE: pr-merge-candidates — cannot create a temp dir" >&2; exit 2; }
trap 'rm -rf "$TMP"' EXIT

# gh_get <outfile> <array|object> <label> <gh args...>
#
# The only place this script runs gh. It refuses a write before gh sees it,
# requires a zero exit, and requires the answer to be the JSON type asked for.
# Both checks are needed: on an HTTP error `gh api` prints the JSON error body
# on STDOUT and exits 1. Measured on gh 2.97.0 on 2026-11-08, a tree request
# for an unknown SHA printed {"message":"Invalid object requested. …",
# "status":"422"}. That is a valid JSON object, the very type the tree call
# asks for, so only the exit status tells the error apart from an answer.
# `gh api --paginate` prints one JSON array per page back to back, so an
# `array` answer is read with `jq -s 'add'`, which joins the pages; one page
# is the same as no pagination.
gh_get() {
  local outfile="$1" want="$2" label="$3" arg rc
  shift 3
  case "$1 ${2:-}" in
    'pr list' | 'api '*) ;;
    *) echo "REFUSE: pr-merge-candidates — refusing gh '$1 ${2:-}': only 'pr list' and 'api' GETs are allowed" >&2; return 2 ;;
  esac
  for arg in "$@"; do
    case "$arg" in
      -X | --method | --method=* | -X* | -f | -F | --field | --field=* | --raw-field | --raw-field=* | --input | --input=*)
        echo "REFUSE: pr-merge-candidates — refusing gh argument '$arg' while reading $label: this script never writes" >&2
        return 2
        ;;
      *) ;; # no write flag
    esac
  done
  gh "$@" >"$TMP/gh.out" 2>"$TMP/gh.err"
  rc=$?
  if [[ "$rc" -ne 0 ]]; then
    echo "pr-merge-candidates: could not read $label (gh exit $rc): $(head -c 400 "$TMP/gh.err")" >&2
    return 2
  fi
  if [[ "$want" = array ]]; then
    jq -e -s 'if length > 0 and all(.[]; type == "array") then add else error("not a JSON array") end' \
      "$TMP/gh.out" >"$outfile" 2>/dev/null
  else
    jq -e 'if type == "object" then . else error("not a JSON object") end' \
      "$TMP/gh.out" >"$outfile" 2>/dev/null
  fi
  if [[ "$?" -ne 0 ]]; then
    echo "pr-merge-candidates: gh answered with something that is not a JSON $want for $label: $(head -c 200 "$TMP/gh.out")" >&2
    return 2
  fi
  return 0
}

# count_of <jq filter> <file> — COUNT is the number jq answers. Anything else
# refuses the run: `[[` takes an empty answer for 0, which reads as "none"
# where it means "could not look".
count_of() {
  COUNT=$(jq "$1" "$2")
  case "$COUNT" in
    '' | *[!0-9]*)
      echo "REFUSE: pr-merge-candidates — jq gave no number for '$1' of ${2##*/}" >&2
      exit 2
      ;;
    *) ;; # a number
  esac
}

# ── Classification, in jq ────────────────────────────────────────────────────
# Every rule lives in this one program so the bash above stays plumbing. The
# entry points are `cheap` (fields from `gh pr list` only), `latest_marker`
# (the latest trusted marker comment) and `full` (everything else).
# shellcheck disable=SC2016  # $vars below are jq variables, not shell ones
JQ_LIB='
# A string we may print: a path, login or dependency name made only of these
# characters, anchored to the whole string (\A…\z: jq'"'"'s `$` also matches
# before a final newline). `:` is in the set because every skill directory in
# this repository is named `ir:<name>` (row #150), and it is not a shell
# metacharacter. Anything else (spaces in a path, bidi or zero-width
# code points, quotes, markup) prints as a placeholder, so a file name cannot
# carry text into the skill'"'"'s PR comment.
def safe: if type == "string" and test("\\A[A-Za-z0-9._/@+:-]{1,200}\\z") then . else "<unusual>" end;

# Invisible and direction-changing code points, the "Trojan Source" and
# hidden-instruction carriers: soft hyphen, Arabic letter mark, Mongolian vowel
# separator, zero-width space/joiners and LRM/RLM, bidi embeddings, overrides
# and isolates, invisible operators, BOM, the Unicode tag block (invisible
# ASCII), and variation selectors. A single U+FE0F after an emoji is ordinary
# text, so U+FE0F alone is allowed and only a run of two or more selectors
# counts. Probed with jq 1.7.1: U+200E, U+E0041 and U+FE00 match, "\u26a0\ufe0f"
# does not. Matched in the title, body and every added line.
def hidden_unicode:
  test("[\u00ad\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u2064\u2066-\u2069\ufeff\ufe00-\ufe0e]|[\udb40\udc00-\udb40\udc7f]|[\udb40\udd00-\udb40\uddef]|[\ufe00-\ufe0f]{2,}");

def check_name: .name // .context // "";
# One check-run or status context → pass | pending | failed. Anything this
# does not recognise is failed, never pass.
def check_state:
  if .__typename == "StatusContext" then
    (if .state == "SUCCESS" then "pass"
     elif .state == "PENDING" or .state == "EXPECTED" then "pending"
     else "failed" end)
  else
    (if .status != "COMPLETED" then "pending"
     elif .conclusion == "SUCCESS" or .conclusion == "NEUTRAL" or .conclusion == "SKIPPED" then "pass"
     else "failed" end)
  end;
def check_success:
  (.__typename == "StatusContext" and .state == "SUCCESS")
  or (.__typename != "StatusContext" and .status == "COMPLETED" and .conclusion == "SUCCESS");

# A check name is chosen by whoever writes the workflow, which a PR can do, so
# only the required names are printed. Every other check reads as `other`.
def shown_check($required): check_name as $n | if ($required | any(. == $n)) then $n else "other" end;

# Whole-name equality, never a prefix or pattern: a check named like an
# advisory one is an ordinary check.
def advisory($advisory): check_name as $n | $advisory | any(. == $n);
def advisory_failed($advisory):
  any((.statusCheckRollup // [])[]; check_state == "failed" and advisory($advisory));

# The macOS jobs CI skips for a covering `local-preflight` status (#2264),
# and the ones this PR'"'"'s checks show skipped. For a trusted PR such a skip
# counts only when tools/lib/local-preflight-verify.sh confirmed the status
# ($verified, filled in by the bash below); every other one is named
# ci-skipped-unverified:<job>, so the PR is skipped and never merged without
# macOS evidence. Every other tier keeps the rules above it.
def macos_jobs: '"$PRM_MACOS_JOBS"';
def skipped_macos:
  [ (.statusCheckRollup // [])[]
    | select(.__typename != "StatusContext" and .status == "COMPLETED" and .conclusion == "SKIPPED")
    | check_name | select(. as $n | macos_jobs | any(. == $n)) ] | unique;

def ci_reasons($required; $advisory; $skipped; $verified):
  (.statusCheckRollup // []) as $checks
  | [ $required[] as $r
      | ($checks | map(select(check_name == $r))) as $m
      | if ($m | length) == 0 then "ci-missing:\($r)"
        elif ($skipped | any(. == $r)) then empty
        elif ($m | all(check_state != "pass")) then empty
        elif ($m | all(check_success)) then empty
        else "ci-required-not-success:\($r)" end ]
  + [ $skipped[] | select(. as $j | $verified | any(. == $j) | not) | "ci-skipped-unverified:\(.)" ]
  + [ $checks[] | select(check_state == "pending") | "ci-pending:\(shown_check($required))" ]
  + [ $checks[] | select(check_state == "failed" and (advisory($advisory) | not)) | "ci-failed:\(shown_check($required))" ];

# UNSTABLE is accepted only with an advisory check red to explain it; any
# other non-green check already skips the PR through ci_reasons. That holds
# only when ci_reasons saw every check, so a list gh may have cut at
# $max_checks (row #157) excuses nothing.
def checks_whole($max_checks): ((.statusCheckRollup // []) | length) < $max_checks;
def mergeable_reasons($advisory; $max_checks):
  if .mergeable == "MERGEABLE" and .mergeStateStatus == "CLEAN" then []
  elif .mergeable == "MERGEABLE" and .mergeStateStatus == "UNSTABLE" and advisory_failed($advisory) and checks_whole($max_checks) then []
  else ["not-clean:\(.mergeable // "null" | safe)/\(.mergeStateStatus // "null" | safe)"] end;

# The tier by login alone. A dependabot CLAIM is confirmed or demoted in
# `full`, from its commits and files.
def login_tier($collab):
  (.author.login // "") as $u
  | if $u == "app/dependabot" and .author.is_bot == true then "dependabot"
    elif .author.is_bot != true and .isCrossRepository == false and ($collab | any(. == $u)) then "trusted"
    else "external" end;

# The daily pass'"'"'s whole answer for an own PR. `own-work` is its only reason:
# a ci-failed or not-clean beside it would hand the PR to Factory'"'"'s PR
# steward, which picks the PRs it repairs by those two.
def own_work($collab):
  if login_tier($collab) == "trusted" then
    { number, head_sha: .headRefOid, author: (.author.login // "" | safe), tier: "trusted",
      reasons: ["own-work"], decision: "skip", sensitive_hits: [], marker: null }
  else empty end;

# $verified: the macOS jobs the verifier confirmed (#2264), [] when none.
def trusted_skipped($collab): if login_tier($collab) == "trusted" then skipped_macos else [] end;
def cheap($required; $advisory; $max_checks; $collab; $verified):
  trusted_skipped($collab) as $skipped
  | { number, head_sha: .headRefOid, author: (.author.login // "" | safe),
      tier: login_tier($collab),
      reasons: ((if .isDraft == false then [] else ["draft"] end)
                + mergeable_reasons($advisory; $max_checks) + (ci_reasons($required; $advisory; $skipped; $verified) | unique)) };

# The marker the skill writes. Only a push collaborator'"'"'s comment counts, so
# an outsider cannot plant a "handled" marker on their own PR.
def marker_re: "<!-- ir:pr-merge sha=(?<sha>[0-9a-f]{40}) verdict=(?<verdict>merge|needs-human) -->";
def latest_marker($collab):
  [ .[] | select((.user.login // "") as $u | $collab | any(. == $u))
        | (.body // "" | capture(marker_re)) as $c
        | {comment_id: .id, updated_at: (.updated_at // ""), sha: $c.sha, verdict: $c.verdict} ]
  | sort_by(.updated_at) | last | del(.updated_at);

# ── Sensitive paths ──
# Two kinds of rule. A LOCATION rule (location_rules below) names a place in
# the tree whose change deserves attention. It is printed in sensitive_hits
# for the review and the report, and never holds a PR by itself: the owner
# decided on 2026-12-22 that the gate holds only suspicious PRs, and editing
# tools/ or a workflow is ordinary work here (that day it held 5 of the 5 PRs
# it had newly decided). Every other rule is about CONTENT a reviewer cannot
# read or that hides something, and it holds. An outsider'"'"'s PR is held by
# `external-author` whatever it touches.
# The issue'"'"'s list, widened (review of #2129) to agent config an agent loads
# from anywhere in the tree: nested `.claude/`, other agents'"'"' directories,
# `.mcp.json`, `CLAUDE.local.md`, and package-manager config (`.npmrc` can set
# `node-options`, which runs code under npm). Matched case-insensitively: on a
# case-insensitive checkout `.Claude/` IS `.claude/` (row #131). Both a file'"'"'s
# new and previous name are matched, so renaming a workflow out of `.github/`
# is still a hit (row #132).
def path_rules: [
  {rule: "github",             re: "^\\.github/"},
  {rule: "agent-config",       re: "(^|/)\\.(claude|pi|codex|cursor|gemini|opencode)/"},
  {rule: "agent-config",       re: "(^|/)\\.mcp\\.json$"},
  {rule: "agent-instructions", re: "(^|/)(AGENTS|CLAUDE)(\\.local)?\\.md$"},
  {rule: "package-manager-config", re: "(^|/)\\.(npmrc|yarnrc|yarnrc\\.yml)$"},
  {rule: "tools",              re: "^tools/"},
  {rule: "install-path",       re: "^site/(install\\.sh|relay\\.sh|appcast\\.xml)$"},
  {rule: "release",            re: "^version\\.json$"},
  {rule: "git-metadata",       re: "(^|/)\\.git(attributes|modules)$"},
  {rule: "binary",             re: "\\.(exe|dll|so|dylib|a|o|bin|jar|war|class|pyc|wasm|node|zip|tar|gz|tgz|bz2|xz|7z|rar|dmg|pkg|deb|rpm|whl|apk|ipa)$"},
  {rule: "minified",           re: "\\.min\\.(js|mjs|cjs|css)$"}
];

def location_rules: ["github", "agent-config", "agent-instructions", "package-manager-config", "tools", "install-path", "release", "git-metadata"];
def holding_hit: .rule as $r | location_rules | any(. == $r) | not;

def path_hits($p):
  if ($p | safe) == "<unusual>" then [{rule: "unusual-path", path: "<unusual>"}]
  else [ path_rules[] | select(.re as $re | $p | test($re; "i")) | {rule, path: $p} ] end;

def lines($c): [ .patch // "" | split("\n")[] | select(startswith($c)) | .[1:] ];

# go.mod / go.work: the only accepted change is a version bump of a module
# that the same patch also removes, plus `go`/`toolchain` directives. A new
# module path, a `replace`, a `use`, or any other directive is a hit.
def gomod_line:
  gsub("^\\s+|\\s+$"; "") as $s
  | ([$s | capture("^(require\\s+)?(?<mod>[^\\s=]+)\\s+v[0-9][^\\s]*(\\s+//\\s*indirect)?$")] | first) as $dep
  | if $s == "" or ($s | test("^(//|\\)$|require\\s*\\($|(go|toolchain)\\s)")) then {kind: "skip"}
    elif $dep != null then {kind: "dep", mod: $dep.mod}
    else {kind: "other"} end;

def gomod_hits:
  .filename as $f
  | [ lines("+")[] | gomod_line ] as $add
  | ([ lines("-")[] | gomod_line | select(.kind == "dep") | .mod ]) as $removed
  | [ $add[] | select(.kind == "dep") | .mod | select(. as $m | $removed | any(. == $m) | not)
      | {rule: "new-dependency", path: "\($f | safe):\(. | safe)"} ]
  + (if any($add[]; .kind == "other") then [{rule: "go-mod-directive", path: ($f | safe)}] else [] end);

# package.json: the only accepted change is a key whose line the same patch
# also removes, with a version-shaped new value. A new key (a new package, a
# new script), a script whose command changed, or a structural line is a hit.
def pkg_line:
  gsub("^\\s+|\\s*,?\\s*$"; "") as $s
  | ([$s | capture("^\"(?<k>[^\"]+)\"\\s*:\\s*\"(?<v>[^\"]*)\"$")] | first) as $c
  | if $s == "" then {kind: "skip"}
    elif $c != null then {kind: "kv", key: $c.k, val: $c.v}
    else {kind: "other"} end;

def pkg_hits:
  .filename as $f
  | [ lines("+")[] | pkg_line ] as $add
  | ([ lines("-")[] | pkg_line | select(.kind == "kv") | .key ]) as $removed_keys
  | [ $add[] | select(.kind == "kv")
      | if (.key as $k | $removed_keys | any(. == $k) | not) then {rule: "package-json-new-key", path: "\($f | safe):\(.key | safe)"}
        elif (.val | test("^[~^]?(>=|<=|>|<|=)?v?[0-9][0-9A-Za-z.+-]*$") | not) then {rule: "package-json-value", path: "\($f | safe):\(.key | safe)"}
        else empty end ]
  + (if any($add[]; .kind == "other") then [{rule: "package-json-structure", path: ($f | safe)}] else [] end);

# $idx is the head tree as {path: entry}, built once per PR in `full`: a lookup
# per changed file instead of a scan of the whole tree (~8.5K entries here).
def content_hits($idx; $max_bytes):
  .filename as $f
  | (if (.patch == null) and .status != "removed" and ((.status == "renamed" and .changes == 0) | not)
       then [{rule: "opaque", path: ($f | safe)}] else [] end)
  + (if .status == "removed" then []
     else $idx[$f] as $blob
       | if $blob == null then [{rule: "not-in-tree", path: ($f | safe)}]
         elif ($blob.size // 0) > $max_bytes then [{rule: "large-file", path: ($f | safe)}]
         else [] end end)
  + (if any(lines("+")[]; test("[A-Za-z0-9+/_-]{200,}")) then [{rule: "base64-blob", path: ($f | safe)}] else [] end)
  + (if any(lines("+")[]; hidden_unicode) then [{rule: "hidden-unicode", path: ($f | safe)}] else [] end)
  + (if ($f | test("(^|/)go\\.(mod|work)$")) then gomod_hits else [] end)
  + (if ($f | test("(^|/)package\\.json$")) then pkg_hits else [] end);

# ── dependabot ──
def manifest_re: "(^|/)(go\\.mod|go\\.sum|go\\.work\\.sum|package\\.json|package-lock\\.json)$";

# dependabot'"'"'s own metadata block in each commit message:
#   updated-dependencies:
#   - dependency-name: X
#     update-type: version-update:semver-minor
#   ...
def updated_deps:
  reduce (split("\n")[]) as $line ({in: false, cur: null, out: []};
    if (.in | not) then (if $line == "updated-dependencies:" then .in = true else . end)
    elif $line == "..." then .in = false
    elif ($line | startswith("- dependency-name: ")) then
      (if .cur != null then .out += [.cur] else . end)
      | .cur = {name: ($line | ltrimstr("- dependency-name: "))}
    elif ($line | startswith("  update-type: ")) and .cur != null then
      .cur.update = ($line | ltrimstr("  update-type: "))
    else . end)
  | .out + (if .cur != null then [.cur] else [] end);

def lead_major: ltrimstr("v") | capture("^(?<m>[0-9]+)").m | tonumber;
def first_from_to:
  [capture("from (?<a>v?[0-9]+(\\.[0-9A-Za-z+-]+)*) to (?<b>v?[0-9]+(\\.[0-9A-Za-z+-]+)*)")] | first;

# A major bump, or a bump this cannot classify, is a hold. update-type is the
# primary signal; an entry without one (dependabot omits it for indirect
# bumps, measured on #2121) falls back to the "from A to B" line, but only in
# a single-dependency commit, where that line cannot belong to another entry.
def major_reasons:
  [ .[] | (.commit.message // "") as $msg | ($msg | updated_deps) as $deps
    | if ($deps | length) == 0 then "dependabot-metadata-missing"
      else $deps[] as $d
        | if $d.update == "version-update:semver-major" then "dependabot-major:\($d.name | safe)"
          elif (($d.update // "") | test("^version-update:semver-(minor|patch)$")) then empty
          elif ($deps | length) == 1 then
            ($msg | first_from_to) as $ft
            | (if $ft == null then null else (try (($ft.a | lead_major) != ($ft.b | lead_major)) catch null) end) as $changed
            | if $changed == null then "dependabot-major-unknown:\($d.name | safe)"
              elif $changed then "dependabot-major:\($d.name | safe)"
              else empty end
          else "dependabot-major-unknown:\($d.name | safe)" end
      end ]
  | unique;

def dependabot_reasons($commits; $files):
  ((if ($commits | length) == 0 then ["dependabot-no-commits"] else [] end)
   + [ $commits[] | select((.author.login // "") != "dependabot[bot]") | "dependabot-foreign-commit" ]
   + [ $commits[] | select(.commit.verification.verified != true) | "dependabot-unverified-commit" ]
   + [ $files[] | select(.filename | test(manifest_re) | not) | "dependabot-non-manifest-file" ])
  | unique;

def full($base; $hold_label; $commits; $files; $tree; $max_files; $max_bytes):
  . as $pr
  | ($base.tier) as $claimed
  | (if $claimed == "dependabot" then dependabot_reasons($commits; $files) else [] end) as $dep_problems
  | (if ($dep_problems | length) > 0 then "external" else $claimed end) as $tier
  | INDEX($tree.tree[]?; .path) as $idx
  | ([ $files[] | path_hits(.filename), (if .previous_filename then path_hits(.previous_filename) else [] end), content_hits($idx; $max_bytes) ]
     | add // [] | unique) as $hits
  | ( (if $tier == "external" then ["external-author"] else [] end)
      + $dep_problems
      + (if $tier == "dependabot" then ($commits | major_reasons) else [] end)
      + (if ($pr.labels // []) | any(.name == $hold_label) then ["needs-human-label"] else [] end)
      + (if ($pr.changedFiles // 0) > $max_files then ["too-many-files"]
         elif ($files | length) != ($pr.changedFiles // -1) then ["file-list-incomplete"] else [] end)
      # `//` would read `false` as missing, so compare to false explicitly:
      # only a tree that says truncated == false is a complete one.
      + (if $tree.truncated != false then ["tree-truncated"] else [] end)
      + (if (($pr.title // "") + "\n" + ($pr.body // "")) | hidden_unicode then ["hidden-unicode-in-description"] else [] end)
      + [ $hits[] | select(holding_hit) | "sensitive:\(.rule)" ] | unique ) as $hold
  | $base + {tier: $tier,
             decision: (if ($hold | length) > 0 then "hold" else "review" end),
             reasons: $hold,
             sensitive_hits: $hits};
'

if ! jq_err=$(jq -n "$JQ_LIB"' 1' 2>&1 >/dev/null); then
  echo "REFUSE: pr-merge-candidates — the embedded jq program does not compile ($(printf '%s' "$jq_err" | head -c 300))" >&2
  exit 2
fi
# A required check listed as advisory would let it be red. Say so loudly
# rather than pick one meaning.
if ! jq -e -n --argjson r "$PRM_REQUIRED_CHECKS" --argjson a "$PRM_ADVISORY_CHECKS" \
  '[$a[] | select(. as $x | $r | index($x))] | length == 0' >/dev/null 2>&1; then
  echo "REFUSE: pr-merge-candidates — a check is in both PRM_REQUIRED_CHECKS and PRM_ADVISORY_CHECKS" >&2
  exit 2
fi

# ── Gather and classify ──────────────────────────────────────────────────────
# refuse_run <what> — a global read failed; nothing can be classified.
refuse_run() {
  echo "REFUSE: pr-merge-candidates — could not read $1; nothing was classified" >&2
  exit 2
}

# `{owner}/{repo}` is resolved by gh from the checkout or GH_REPO.
gh_get "$TMP/collab.raw" array "push collaborators" \
  api --paginate 'repos/{owner}/{repo}/collaborators?permission=push&per_page=100' ||
  refuse_run "the push-collaborator list"
jq -c '[.[] | .login // empty]' "$TMP/collab.raw" >"$TMP/collab.json" || exit 2
count_of length "$TMP/collab.json"
if [[ "$COUNT" -eq 0 ]]; then
  # Every PR would read as external, which fails closed but would also make a
  # silent API change look like "nobody is trusted". Say it instead.
  echo "REFUSE: pr-merge-candidates — the push-collaborator list came back empty" >&2
  exit 2
fi

gh_get "$TMP/prs.json" array "open pull requests" \
  pr list --state open --limit "$PRM_LIST_LIMIT" --json "$PRM_PR_FIELDS" ||
  refuse_run "the open-PR list"
count_of length "$TMP/prs.json"
if [[ "$COUNT" -ge "$PRM_LIST_LIMIT" ]]; then
  echo "REFUSE: pr-merge-candidates — $PRM_LIST_LIMIT or more open PRs; the list may be truncated" >&2
  exit 2
fi

case "$only" in
  '' | all) ;;
  *)
    jq --argjson n "$only" '[.[] | select(.number == $n)]' "$TMP/prs.json" >"$TMP/one.json" || exit 2
    count_of length "$TMP/one.json"
    if [[ "$COUNT" -ne 1 ]]; then
      echo "REFUSE: pr-merge-candidates — #$only is not an open PR; nothing was classified" >&2
      exit 2
    fi
    mv "$TMP/one.json" "$TMP/prs.json"
    ;;
esac

# verified_jobs <statuses.json> <head-sha> <author> <jobs> — a JSON array of
# the <jobs> tools/lib/local-preflight-verify.sh (this checkout's copy, never
# the PR's) judges covered. The tier already required a branch of this
# repository, so the head and base repository are passed as the same name.
# PRM_LOCAL_PREFLIGHT_LIST overrides the list for tests.
verified_jobs() {
  local lib out
  lib=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/lib
  out=$(bash "$lib/local-preflight-verify.sh" judge \
    --list "${PRM_LOCAL_PREFLIGHT_LIST:-$lib/local-preflight-covered.tsv}" \
    --statuses "$1" --sha "$2" --author "$3" --head-repo this --base-repo this --jobs "$4" 2>/dev/null)
  case $? in 0 | 3) ;; *) return 1 ;; esac
  printf '%s\n' "$out" | awk -F '\t' '$2 == "covered" { print $1 }' | jq -R . | jq -cs .
}

# emit <jq args...> — append one result row built from this PR's base.json.
emit() {
  jq -c "$@" "$TMP/base.json" >>"$TMP/results.jsonl"
}

# unreadable <what> — one of this PR's own reads failed. Only the two global
# reads refuse the whole run: a PR whose files API answers an error (GitHub
# returns HTTP 422 for a diff "taking too long to generate") must not become an
# off-switch for every other PR, and it still fails closed. Without its
# comments the marker is unknown, so that PR is `skip` (nothing may be written
# to it) and is tried again next run. Any later read failure is an ordinary
# `hold` that keeps the marker already read, exactly like `too-many-files`.
unreadable() {
  if [[ "$1" = comments ]]; then
    emit --arg what "$1" '. + {decision: "skip", reasons: ["unreadable:\($what)"], sensitive_hits: [], marker: null}'
  else
    emit --arg what "$1" --slurpfile m "$TMP/marker.json" \
      '. + {decision: "hold", reasons: ["unreadable:\($what)"], sensitive_hits: [], marker: $m[0]}'
  fi
}

: >"$TMP/results.jsonl"
for num in $(jq -r '.[].number' "$TMP/prs.json"); do
  jq --argjson n "$num" '.[] | select(.number == $n)' "$TMP/prs.json" >"$TMP/pr.json"

  if [[ -z "$only" ]]; then
    jq -c --slurpfile collab "$TMP/collab.json" "$JQ_LIB"' own_work($collab[0])' "$TMP/pr.json" >"$TMP/own.json" || exit 2
    if [[ -s "$TMP/own.json" ]]; then
      cat "$TMP/own.json" >>"$TMP/results.jsonl"
      continue
    fi
  fi

  # A trusted PR whose go-test, swift-build or swift-test CI skipped
  # (#2264): the skip counts only when this checkout's verifier confirms a
  # covering local-preflight status on the head. A read that fails confirms
  # nothing.
  echo '[]' >"$TMP/verified.json"
  skipped=$(jq -r --slurpfile collab "$TMP/collab.json" "$JQ_LIB"' trusted_skipped($collab[0]) | join(" ")' "$TMP/pr.json") || exit 2
  if [[ -n "$skipped" ]]; then
    pr_head=$(jq -r '.headRefOid' "$TMP/pr.json")
    if gh_get "$TMP/statuses.json" array "statuses of #$num" \
      api "repos/{owner}/{repo}/commits/$pr_head/statuses?per_page=100"; then
      verified_jobs "$TMP/statuses.json" "$pr_head" "$(jq -r '.author.login // ""' "$TMP/pr.json")" "$skipped" \
        >"$TMP/verified.json" || echo '[]' >"$TMP/verified.json"
    fi
  fi

  jq -c --argjson required "$PRM_REQUIRED_CHECKS" --argjson advisory "$PRM_ADVISORY_CHECKS" \
    --argjson max_checks "$PRM_MAX_CHECKS" \
    --slurpfile collab "$TMP/collab.json" --slurpfile verified "$TMP/verified.json" \
    "$JQ_LIB"' cheap($required; $advisory; $max_checks; $collab[0]; $verified[0])' "$TMP/pr.json" >"$TMP/base.json" || exit 2

  count_of '.reasons | length' "$TMP/base.json"
  if [[ "$COUNT" -gt 0 ]]; then
    emit '. + {decision: "skip", sensitive_hits: [], marker: null}'
    continue
  fi

  if ! gh_get "$TMP/comments.json" array "comments on #$num" \
    api --paginate "repos/{owner}/{repo}/issues/$num/comments?per_page=100"; then
    unreadable comments
    continue
  fi
  jq -c --slurpfile collab "$TMP/collab.json" \
    "$JQ_LIB"' latest_marker($collab[0])' "$TMP/comments.json" >"$TMP/marker.json" || exit 2

  head_sha=$(jq -r '.head_sha' "$TMP/base.json")
  if [[ "$(jq -r '.sha // ""' "$TMP/marker.json")" = "$head_sha" ]]; then
    emit --slurpfile m "$TMP/marker.json" \
      '. + {decision: "skip", reasons: ["handled:\(.head_sha)"], sensitive_hits: [], marker: $m[0]}'
    continue
  fi

  if ! gh_get "$TMP/files.json" array "files of #$num" \
    api --paginate "repos/{owner}/{repo}/pulls/$num/files?per_page=100"; then
    unreadable files
    continue
  fi
  if ! gh_get "$TMP/tree.json" object "tree of #$num at $head_sha" \
    api "repos/{owner}/{repo}/git/trees/$head_sha?recursive=1"; then
    unreadable tree
    continue
  fi
  if [[ "$(jq -r '.tier' "$TMP/base.json")" = dependabot ]]; then
    if ! gh_get "$TMP/commits.json" array "commits of #$num" \
      api --paginate "repos/{owner}/{repo}/pulls/$num/commits?per_page=100"; then
      unreadable commits
      continue
    fi
  else
    echo '[]' >"$TMP/commits.json"
  fi

  jq -c --slurpfile base "$TMP/base.json" \
    --slurpfile commits "$TMP/commits.json" --slurpfile files "$TMP/files.json" \
    --slurpfile tree "$TMP/tree.json" --slurpfile marker "$TMP/marker.json" \
    --arg hold_label "$PRM_HOLD_LABEL" \
    --argjson max_files "$PRM_MAX_FILES" --argjson max_bytes "$PRM_MAX_FILE_BYTES" \
    "$JQ_LIB"' full($base[0]; $hold_label; $commits[0]; $files[0]; $tree[0]; $max_files; $max_bytes) + {marker: $marker[0]}' \
    "$TMP/pr.json" >>"$TMP/results.jsonl" || exit 2
done

# The exit status is what starts the Factory gate's agent, so it follows
# needs_agent, not actionable. Before, the gate started a full agent run whose
# only PR was a trusted hold, just to add a label and rewrite a marker (filed
# five times as friction by the gate's merge runs, up to 2026-12-06).
jq -s '{actionable: (map(select(.decision != "skip")) | length),
        needs_agent: (map(select(.decision == "review" or (.decision == "hold" and any(.reasons[]; . == "external-author")))) | length),
        prs: .}' "$TMP/results.jsonl" >"$TMP/out.json" || exit 2
# Counted before anything is printed: a refusal leaves stdout empty.
count_of .needs_agent "$TMP/out.json"
cat "$TMP/out.json"
if [[ "$COUNT" -gt 0 ]]; then
  exit 0
fi
exit 1
