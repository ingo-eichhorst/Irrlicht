#!/usr/bin/env bash
# local-preflight.sh — the `local-preflight` commit-status contract (#2239):
# the covered-gate list, the host each `gh` login attests for, and the poster
# behind `tools/preflight.sh --attest --post`. Sourced, never executed.
#
#   . tools/lib/local-preflight.sh
#   local_preflight_list_check <list>              # 0 valid, 2 malformed (said why)
#   host=$(local_preflight_host_for_login <list> <login>)   # 1 unmapped
#   local_preflight_covered <list> <host>          # "<group>\t<gate>" per covered row
#   hash=$(local_preflight_hash <list>)            # first 12 hex of its sha256
#   local_preflight_description <host> <hash> <n>  # the status description
#   local_preflight_post <root> <results> <scope> <self-skips> <start-head>
#
# docs/ci-gates.md, "The local-preflight attestation", is the spec. The
# verifier, tools/lib/local-preflight-verify.sh (#2264), reads this file and
# the list from the base ref.
#
# Shell options: requires nothing of the caller's and changes none. Every
# function returns a status; none exits.

# The contract. A change to any of these is a change to what the verifier
# (#2264) checks.
LOCAL_PREFLIGHT_CONTEXT="local-preflight"
LOCAL_PREFLIGHT_FORMAT="v1"
# Repo-relative. One file for every host: see its header for the record kinds.
LOCAL_PREFLIGHT_LIST="tools/lib/local-preflight-covered.tsv"
# The description grammar: `v1 host=<id> covered=<hash12> gates=<n>`, at most
# 140 characters (GitHub's limit for a status description).
LOCAL_PREFLIGHT_DESC_RE='^v1 host=[a-z0-9][a-z0-9-]* covered=[0-9a-f]{12} gates=[1-9][0-9]*$'
LOCAL_PREFLIGHT_DESC_MAX=140

_local_preflight_loud() {
  printf 'attest: %s\n' "$*" >&2
}

# local_preflight_list_check <list> — validate the whole list. 0 when every
# line is a comment, a blank line or a well-formed record; 2 otherwise, with
# the first bad line named on stderr. A list it cannot read is malformed too:
# a check that cannot parse its input refuses rather than checking less.
#
# Records (tab-separated, exact field counts):
#   format  v1
#   host    <host-id>  <gh-login>
#   gate    <host-id>  <ci-check>  <group>  <preflight-gate>  covered|excluded  <reason>
# The `format` record comes first; host ids and logins are unique; a gate row
# names a host that has a `host` record and appears once per (host, ci-check).
local_preflight_list_check() {
  local list="${1:-}" out rc
  if [[ -z "$list" ]] || [[ ! -r "$list" ]]; then
    _local_preflight_loud "cannot read the covered-gate list '${list}'."
    return 2
  fi
  rc=0
  # bad() is declared on the opening line: shell-lib-errexit_test.sh's scan
  # reads a line that starts with `function` as a ksh-style shell function.
  out=$(awk -F '\t' 'function bad(msg) { printf "line %d: %s\n", NR, msg; failed = 1; exit 2 }
    /^#/ || /^[[:space:]]*$/ { next }
    {
      if (!seen_format) {
        if ($1 != "format" || NF != 2 || $2 != "v1") bad("the first record must be `format<TAB>v1`")
        seen_format = 1
        next
      }
      if ($1 == "format") bad("a second format record")
      if ($1 == "host") {
        if (NF != 3) bad("a host record has 3 fields, this has " NF)
        if ($2 !~ /^[a-z0-9][a-z0-9-]*$/) bad("host id `" $2 "` is not [a-z0-9-]")
        if ($3 !~ /^[A-Za-z0-9][A-Za-z0-9-]*$/) bad("login `" $3 "` is not a GitHub login")
        if ($2 in host) bad("host `" $2 "` is declared twice")
        if ($3 in login) bad("login `" $3 "` is mapped twice")
        host[$2] = 1; login[$3] = 1
        next
      }
      if ($1 == "gate") {
        if (NF != 7) bad("a gate record has 7 fields, this has " NF)
        if (!($2 in host)) bad("gate row for host `" $2 "`, which has no host record above it")
        if ($3 == "" || $4 !~ /^[a-z]+$/ || $5 == "") bad("empty ci-check or gate, or a group that is not [a-z]")
        if ($6 != "covered" && $6 != "excluded") bad("status `" $6 "` is neither covered nor excluded")
        if ($7 == "") bad("a gate row without a reason")
        k = $2 SUBSEP $3
        if (k in row) bad("host `" $2 "` lists `" $3 "` twice")
        row[k] = 1
        next
      }
      bad("unknown record kind `" $1 "`")
    }
    END {
      if (failed) exit 2
      if (!seen_format) { print "no `format` record"; exit 2 }
    }' "$list" 2>&1) || rc=$?
  if [[ "$rc" -ne 0 ]]; then
    _local_preflight_loud "the covered-gate list $list is malformed: ${out:-awk exit $rc}"
    return 2
  fi
  return 0
}

# local_preflight_host_for_login <list> <login> — print the host id the login
# attests for. 1 when no host record names it.
local_preflight_host_for_login() {
  local h
  h=$(awk -F '\t' -v l="${2:-}" '$1 == "host" && $3 == l { print $2; exit }' "$1") || return 2
  [[ -n "$h" ]] || return 1
  printf '%s\n' "$h"
}

# local_preflight_covered <list> <host> — print "<group>\t<gate>" for each row
# the host covers, in list order. Rows of other hosts and excluded rows are
# never printed: a host claims only what its own probe showed.
local_preflight_covered() {
  awk -F '\t' -v h="${2:-}" '$1 == "gate" && $2 == h && $6 == "covered" { print $4 "\t" $5 }' "$1"
}

# local_preflight_hash <list> — the first 12 hex digits of the list file's
# sha256, over its bytes as they are on disk.
local_preflight_hash() {
  local h
  if command -v shasum >/dev/null 2>&1; then
    h=$(shasum -a 256 <"$1") || return 2
  elif command -v sha256sum >/dev/null 2>&1; then
    h=$(sha256sum <"$1") || return 2
  else
    _local_preflight_loud "neither shasum nor sha256sum is installed; cannot hash the covered-gate list."
    return 2
  fi
  h=${h%% *}
  case "$h" in
    *[!0-9a-f]* | '') _local_preflight_loud "the sha256 tool printed '$h', not a digest."; return 2 ;;
    *) ;; # hex digits; their number is checked next
  esac
  [[ "${#h}" -eq 64 ]] || { _local_preflight_loud "the sha256 tool printed '$h', not a digest."; return 2; }
  printf '%s\n' "${h:0:12}"
}

# local_preflight_description <host> <hash12> <n> — print the description, or
# 2 when it does not match LOCAL_PREFLIGHT_DESC_RE or is too long.
local_preflight_description() {
  local d="$LOCAL_PREFLIGHT_FORMAT host=${1:-} covered=${2:-} gates=${3:-}"
  if ! grep -Eq "$LOCAL_PREFLIGHT_DESC_RE" <<<"$d" || [[ "${#d}" -gt "$LOCAL_PREFLIGHT_DESC_MAX" ]]; then
    _local_preflight_loud "the description '$d' does not match the v1 grammar."
    return 2
  fi
  printf '%s\n' "$d"
}

_local_preflight_refuse() {
  printf 'attest: NOT POSTED — precondition failed: %s\n' "$*" >&2
}

# local_preflight_post <root> <results> <scope> <self-skips> <start-head>
#
# Post one `local-preflight` status on HEAD, or nothing. The list is validated
# first (local_preflight_list_check); then the preconditions are checked in
# this order and the first that fails is named:
#   1. clean tree: `git status --porcelain` prints nothing;
#   2. pushed HEAD: HEAD is still <start-head> (the commit the gates ran on),
#      on a branch whose remote is a configured remote (never `.`), and that
#      remote has exactly that commit at refs/heads/<branch>;
#   3. strict: MUTATION_FIXTURES_STRICT=1, <scope> is `full` (never a --changed
#      run), and `gh api user` names a login the list maps to a host;
#   4. all passed: the host covers at least one gate, every covered gate has a
#      PASS or CACHED row in <results> (`<gate>\t<result>` lines), and no file
#      skipped itself inside one (<self-skips> is empty).
# Then exactly one `gh api` POST. 0 posted; 1 refused or the POST failed.
local_preflight_post() {
  local root="${1:-}" results="${2:-}" scope="${3:-}" skips="${4:-}" start="${5:-}"
  local list="$root/$LOCAL_PREFLIGHT_LIST" porcelain head branch remote ls rc remote_sha
  local login host covered group gate result bad="" n=0 hash desc

  if ! local_preflight_list_check "$list"; then
    _local_preflight_refuse "the covered-gate list cannot be read or is malformed."
    return 1
  fi

  # 1. clean tree
  if ! porcelain=$(git -C "$root" status --porcelain 2>/dev/null); then
    _local_preflight_refuse "clean tree — git status failed in $root, so cleanliness is unknown."
    return 1
  fi
  if [[ -n "$porcelain" ]]; then
    _local_preflight_refuse "clean tree — the worktree has changes nothing ran on:"
    printf '%s\n' "$porcelain" | sed 's/^/    /' >&2
    return 1
  fi

  # 2. pushed HEAD
  if ! head=$(git -C "$root" rev-parse --verify -q 'HEAD^{commit}'); then
    _local_preflight_refuse "pushed HEAD — HEAD does not name a commit."
    return 1
  fi
  if [[ -z "$start" ]] || [[ "$head" != "$start" ]]; then
    _local_preflight_refuse "pushed HEAD — HEAD is $head, but the gates ran on ${start:-an unknown commit}."
    return 1
  fi
  if ! branch=$(git -C "$root" symbolic-ref -q --short HEAD); then
    _local_preflight_refuse "pushed HEAD — HEAD is detached; only a branch head can carry the status a PR reads."
    return 1
  fi
  remote=$(git -C "$root" config --get "branch.$branch.remote" 2>/dev/null) || remote=origin
  # A branch whose upstream is a local branch has remote `.`, and asking `.`
  # reads this repository, where HEAD is always "pushed". Only a configured
  # remote can say what was pushed.
  if [[ "$remote" = . ]] || ! git -C "$root" remote get-url "$remote" >/dev/null 2>&1; then
    _local_preflight_refuse "pushed HEAD — $branch tracks '$remote', which is not a configured remote, so nothing shows HEAD was pushed."
    return 1
  fi
  rc=0
  # The exact ref, never a pattern (tools/lib/ref-exists.sh has the history).
  ls=$(git -C "$root" -c http.lowSpeedLimit=1000 -c http.lowSpeedTime=10 \
    ls-remote --exit-code --heads "$remote" "refs/heads/$branch" 2>/dev/null) || rc=$?
  if [[ "$rc" -eq 2 ]]; then
    _local_preflight_refuse "pushed HEAD — $remote has no branch $branch. Push it first."
    return 1
  fi
  if [[ "$rc" -ne 0 ]]; then
    _local_preflight_refuse "pushed HEAD — could not ask $remote for refs/heads/$branch (git ls-remote exit $rc)."
    return 1
  fi
  remote_sha=$(printf '%s\n' "$ls" | awk -F '\t' -v r="refs/heads/$branch" '$2 == r { print $1 }')
  if [[ "$remote_sha" != "$head" ]]; then
    _local_preflight_refuse "pushed HEAD — $remote has ${remote_sha:-nothing} at $branch, HEAD is $head. Push it first."
    return 1
  fi

  # 3. strict, unscoped, and a login the list maps to a host
  if [[ "${MUTATION_FIXTURES_STRICT:-}" != 1 ]]; then
    _local_preflight_refuse "strict — MUTATION_FIXTURES_STRICT is not 1, so a mutation suite on a dirty tree could have passed without running."
    return 1
  fi
  if [[ "$scope" != full ]]; then
    _local_preflight_refuse "strict — this run was scoped ($scope); only a full run, whose CACHED rows answer from full records, attests."
    return 1
  fi
  if ! login=$(cd "$root" && gh api user --jq .login 2>/dev/null) || [[ -z "$login" ]]; then
    _local_preflight_refuse "host — \`gh api user\` did not answer, so the poster's login is unknown."
    return 1
  fi
  if ! host=$(local_preflight_host_for_login "$list" "$login"); then
    _local_preflight_refuse "host — the gh login $login maps to no host in $LOCAL_PREFLIGHT_LIST."
    return 1
  fi

  # 4. every covered gate passed
  covered=$(local_preflight_covered "$list" "$host")
  if [[ -z "$covered" ]]; then
    _local_preflight_refuse "all passed — host $host covers no gate, so there is nothing to attest."
    return 1
  fi
  if [[ -z "$results" ]] || [[ ! -r "$results" ]]; then
    _local_preflight_refuse "all passed — the results table '$results' cannot be read."
    return 1
  fi
  while IFS=$'\t' read -r group gate; do
    [[ -n "$gate" ]] || continue
    n=$((n + 1))
    result=$(awk -F '\t' -v g="$gate" '$1 == g { r = $2 } END { print r }' "$results")
    case "$result" in
      PASS | CACHED) ;;
      '') bad="$bad"$'\n'"    $gate (group $group): no row — it did not run in this invocation" ;;
      *) bad="$bad"$'\n'"    $gate (group $group): $result" ;;
    esac
  done <<<"$covered"
  if [[ -n "$bad" ]]; then
    _local_preflight_refuse "all passed — host $host covers these, and they are neither PASS nor CACHED:$bad"
    return 1
  fi
  if [[ -z "$skips" ]] || [[ ! -e "$skips" ]]; then
    _local_preflight_refuse "all passed — the self-skip log '$skips' is missing, so a self-skip could not be seen."
    return 1
  fi
  if [[ -s "$skips" ]]; then
    _local_preflight_refuse "all passed — files skipped themselves inside a covered gate; a self-skip is never a pass:"
    sed 's/^/    /' "$skips" >&2
    return 1
  fi

  hash=$(local_preflight_hash "$list") || { _local_preflight_refuse "the covered-gate list cannot be hashed."; return 1; }
  desc=$(local_preflight_description "$host" "$hash" "$n") || { _local_preflight_refuse "no valid description."; return 1; }
  if ! (cd "$root" && gh api -X POST "repos/{owner}/{repo}/statuses/$head" \
    -f state=success -f "context=$LOCAL_PREFLIGHT_CONTEXT" -f "description=$desc" \
    --jq '"posted: \(.context) \(.state) on '"$head"' by \(.creator.login) at \(.created_at): \(.description)"'); then
    _local_preflight_refuse "the POST itself failed (gh api exit non-zero); nothing is known to be posted."
    return 1
  fi
  return 0
}
