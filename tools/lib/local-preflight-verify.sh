#!/usr/bin/env bash
# local-preflight-verify.sh — which macOS CI jobs a `local-preflight` commit
# status covers (#2264). It is the one verifier: the decision job in test.yml
# and the one in macos-swift.yml run it from the BASE ref's checkout, so a PR
# cannot loosen the verifier, its list or its contract (the workflow file is
# the PR's own: see docs/ci-gates.md), and tools/pr-merge-candidates.sh runs
# its own checkout's copy. Executed, never sourced.
#
#   local-preflight-verify.sh judge --list <tsv> --statuses <json> --sha <sha>
#       --author <login> --head-repo <owner/name> --base-repo <owner/name>
#       [--jobs "<job> ..."] [--landed-tree <id> --attested-tree <id>]
#
#     Reads nothing from the network. <json> is the answer of
#     `GET repos/<repo>/commits/<sha>/statuses`. Prints one line per job:
#     `<job>\tcovered\t<who, when, hash>` or `<job>\tnot-covered\t<why>`.
#     Exit 0 when it judged, 3 when it judged and the only reason is that the
#     commit has no `local-preflight` status yet (a poll may wait for one), 2
#     on a usage error, with nothing printed. A caller reads a job as covered
#     only from a `covered` line for it; no line is not covered.
#
#   local-preflight-verify.sh decide --event pull_request|push --repo <owner/name>
#       --sha <sha> --list <tsv> --jobs "<job> ..." --output <file>
#       [--author <login> --head-repo <owner/name>] [--deadline <s>] [--interval <s>]
#
#     The decision job's driver. `gh api` GETs only. pull_request: judge the
#     head <sha>, polling for its status until <deadline> seconds have passed.
#     push: find the merged PR behind <sha> (GET commits/<sha>/pulls), judge
#     that PR's final head, and require the pushed commit's tree to be that
#     head's tree: the tree the local run tested (#2264's reading (b)). A push
#     with no merged PR runs in full. Appends `<job_with_underscores>=covered`
#     or `=not-covered` to <file> once, at the end, and prints one
#     `::notice` per job naming who covered it, or why not, and the elapsed
#     time. Exit 0 when it decided (covered or not), 2 on a usage error.
#
# The jobs: go-test (test.yml), swift-build and swift-test (macos-swift.yml).
# A job is covered by a status only when all of these hold, every one read
# from <list>, which the workflow takes from the base ref:
#   1. <list> passes local_preflight_list_check;
#   2. <author> is a login with a `host` record in <list> (the allowlist), and
#      <head-repo> is <base-repo> (not a fork);
#   3. the newest `local-preflight` status on <sha> is `success`;
#   4. its description matches LOCAL_PREFLIGHT_DESC_RE (format v1);
#   5. its creator is the login <list> maps to the host the description names;
#   6. its `covered=` hash is the hash of <list>;
#   7. that host has at least one row for the job, every one is covered, and
#      go-test has one for the gate `tools/lib mutation suites` (#2237);
#   8. (push) the landed tree is the attested tree.
# Anything unreadable is not covered. docs/ci-gates.md, "CI skips a covered
# macOS job (#2264)", is the spec.
set -uo pipefail

LPV_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P) || exit 2
# shellcheck source=local-preflight.sh
. "$LPV_DIR/local-preflight.sh" || { echo "local-preflight-verify: cannot load $LPV_DIR/local-preflight.sh" >&2; exit 2; }

LPV_ALL_JOBS="go-test swift-build swift-test"

# lpv_check_of <job> — the job's <ci-check> in the list: rows naming it, or
# naming one of its steps (`<check>/<step>`), belong to it.
lpv_check_of() {
  case "$1" in
    go-test) echo "test.yml/go-test" ;;
    swift-build) echo "macos-swift.yml/swift-build" ;;
    swift-test) echo "macos-swift.yml/swift-test" ;;
    *) return 1 ;;
  esac
}

# lpv_required_gate <job> — a preflight gate without whose covered row the job
# is never covered; prints nothing for a job that has none. go-test's is the
# mutation suites (#2237): a same-repo PR's CI skips them, and preflight runs
# them in a gate apart from the rest of tools/lib. If go-test could be covered
# without that gate, `main` could skip go-test on the attested tree and the
# suites would run nowhere on GitHub. A `covered` row means the poster required
# that gate's PASS from a full, strict attest run, which runs every suite or
# reports SKIP (tools/preflight.sh, mutation_suites_plan).
lpv_required_gate() {
  case "$1" in
    go-test) echo "tools/lib mutation suites" ;;
  esac
}

# lpv_safe <text> — what may go into a notice: login, timestamp and id
# characters only, at most 100 of them, so a value cannot carry a newline or a
# workflow command.
lpv_safe() {
  local s
  s=$(printf '%s' "${1:-}" | LC_ALL=C tr -cd 'A-Za-z0-9._/:@+[]-' | cut -c1-100)
  printf '%s' "${s:-<empty>}"
}

lpv_usage() {
  echo "local-preflight-verify: $*" >&2
  echo "usage: local-preflight-verify.sh judge|decide [options] (see the header)" >&2
  exit 2
}

# lpv_host_rows <list> <host> <check> — "<status>\t<ci-check>\t<gate>" for each
# of the host's rows that belong to <check>.
lpv_host_rows() {
  awk -F '\t' -v h="$2" -v c="$3" \
    '$1 == "gate" && $2 == h && ($3 == c || index($3, c "/") == 1) { print $6 "\t" $3 "\t" $5 }' "$1"
}

# lpv_coverable <list> <job> — true when some host covers every row of the
# job, its required gate's included, so a status could cover it at all. decide
# does not wait for a status that could not cover anything.
lpv_coverable() {
  local check
  check=$(lpv_check_of "$2") || return 1
  awk -F '\t' -v c="$check" -v g="$(lpv_required_gate "$2")" '
    $1 == "gate" && ($3 == c || index($3, c "/") == 1) { n[$2]++; if ($6 != "covered") bad[$2] = 1; if ($5 == g) has[$2] = 1 }
    END { for (h in n) if (!(h in bad) && (g == "" || h in has)) found = 1; exit found ? 0 : 1 }' "$1"
}

# ---- judge -----------------------------------------------------------------

# lpv_all <jobs> <verdict> <why> — the same line for every job.
lpv_all() {
  local j
  for j in $1; do printf '%s\t%s\t%s\n' "$j" "$2" "$3"; done
}

lpv_judge() {
  local list="" statuses="" sha="" author="" head_repo="" base_repo="" jobs="$LPV_ALL_JOBS"
  local landed="" attested="" push=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --list) list="${2-}"; shift 2 ;;
      --statuses) statuses="${2-}"; shift 2 ;;
      --sha) sha="${2-}"; shift 2 ;;
      --author) author="${2-}"; shift 2 ;;
      --head-repo) head_repo="${2-}"; shift 2 ;;
      --base-repo) base_repo="${2-}"; shift 2 ;;
      --jobs) jobs="${2-}"; shift 2 ;;
      --landed-tree) landed="${2-}"; push=1; shift 2 ;;
      --attested-tree) attested="${2-}"; push=1; shift 2 ;;
      *) lpv_usage "judge: unknown argument '$1'" ;;
    esac
  done
  [ -n "$list" ] && [ -n "$statuses" ] && [ -n "$sha" ] || lpv_usage "judge needs --list, --statuses and --sha"
  local j
  for j in $jobs; do lpv_check_of "$j" >/dev/null || lpv_usage "judge: unknown job '$j'"; done
  [ -n "$jobs" ] || lpv_usage "judge: --jobs is empty"

  # 1. the list
  if ! local_preflight_list_check "$list" 2>/dev/null; then
    lpv_all "$jobs" not-covered "the base ref's covered-gate list is missing, unreadable or malformed"
    return 0
  fi

  # 2. who wrote the PR, and from where
  if ! awk -F '\t' -v l="$author" '$1 == "host" && $3 == l { f = 1 } END { exit f ? 0 : 1 }' "$list"; then
    lpv_all "$jobs" not-covered "author $(lpv_safe "$author") is not on the allowlist (the base list's host logins)"
    return 0
  fi
  if [ -z "$head_repo" ] || [ "$head_repo" != "$base_repo" ]; then
    lpv_all "$jobs" not-covered "the head repo $(lpv_safe "$head_repo") is not the base repo $(lpv_safe "$base_repo") (a fork, or unknown)"
    return 0
  fi

  # 3. the newest local-preflight status
  local latest rc=0
  latest=$(jq -r --arg ctx "$LOCAL_PREFLIGHT_CONTEXT" '
      if type != "array" then error("not a JSON array") else . end
      | [ .[] | select(type == "object" and .context == $ctx) ]
      | sort_by(.created_at // "", .id // 0) | last
      | if . == null then "NONE"
        else [ .state, .creator.login, .description, .created_at ]
             | map(if . == null or . == "" then "-" else tostring end) | @tsv end' \
    "$statuses" 2>/dev/null) || rc=$?
  if [ "$rc" -ne 0 ] || [ -z "$latest" ]; then
    lpv_all "$jobs" not-covered "the statuses of $(lpv_safe "$sha") could not be read as a JSON array"
    return 0
  fi
  if [ "$latest" = NONE ]; then
    lpv_all "$jobs" not-covered "no $LOCAL_PREFLIGHT_CONTEXT status on $(lpv_safe "$sha")"
    return 3
  fi
  # jq wrote `-` for an empty field: tab is IFS white space, so `read` would
  # merge two tabs and shift every field after an empty one.
  local state creator desc created
  IFS=$'\t' read -r state creator desc created <<<"$latest"
  if [ "$state" != success ]; then
    lpv_all "$jobs" not-covered "the newest $LOCAL_PREFLIGHT_CONTEXT status on $(lpv_safe "$sha") is $(lpv_safe "$state"), not success"
    return 0
  fi

  # 4. the description: format v1, host, hash
  if ! printf '%s\n' "$desc" | grep -Eq "$LOCAL_PREFLIGHT_DESC_RE"; then
    lpv_all "$jobs" not-covered "the newest $LOCAL_PREFLIGHT_CONTEXT status's description does not match the $LOCAL_PREFLIGHT_FORMAT grammar"
    return 0
  fi
  local host hash
  host=$(printf '%s\n' "$desc" | sed -n 's/^.* host=\([^ ]*\) .*$/\1/p')
  hash=$(printf '%s\n' "$desc" | sed -n 's/^.* covered=\([^ ]*\) .*$/\1/p')

  # 5. the creator is the host's own login
  local host_login
  host_login=$(awk -F '\t' -v h="$host" '$1 == "host" && $2 == h { print $3; exit }' "$list")
  if [ -z "$host_login" ] || [ "$creator" != "$host_login" ]; then
    lpv_all "$jobs" not-covered "the status names host $(lpv_safe "$host"), whose login in the base list is $(lpv_safe "$host_login"), but $(lpv_safe "$creator") posted it"
    return 0
  fi

  # 6. the covered-gate hash is the base list's
  local want
  if ! want=$(local_preflight_hash "$list" 2>/dev/null) || [ "$hash" != "$want" ]; then
    lpv_all "$jobs" not-covered "the status attests list $(lpv_safe "$hash"), and the base ref's list is $(lpv_safe "$want"): stale, or the PR changed the list"
    return 0
  fi

  # 8. push: the landed tree is the attested tree
  if [ "$push" = 1 ] && { [ -z "$landed" ] || [ "$landed" != "$attested" ]; }; then
    lpv_all "$jobs" not-covered "the landed tree $(lpv_safe "$landed") is not the attested head's tree $(lpv_safe "$attested"): main moved under the PR after it was attested"
    return 0
  fi

  # 7. per job: every row of the job is covered on that host, and its required
  # gate has one
  local check rows nrows excluded required
  for j in $jobs; do
    check=$(lpv_check_of "$j")
    rows=$(lpv_host_rows "$list" "$host" "$check")
    nrows=$(printf '%s' "$rows" | grep -c .)
    excluded=$(printf '%s\n' "$rows" | awk -F '\t' '$1 != "covered" && $2 != "" { print $2; exit }')
    required=$(lpv_required_gate "$j")
    if [ "$nrows" -eq 0 ]; then
      printf '%s\tnot-covered\thost %s has no row for %s in the base list\n' "$j" "$(lpv_safe "$host")" "$check"
    elif [ -n "$excluded" ]; then
      printf '%s\tnot-covered\thost %s does not cover %s\n' "$j" "$(lpv_safe "$host")" "$(printf '%s' "$excluded" | LC_ALL=C tr -cd 'A-Za-z0-9 ._/()+-' | cut -c1-120)"
    elif [ -n "$required" ] && ! printf '%s\n' "$rows" |
      awk -F '\t' -v g="$required" '$1 == "covered" && $3 == g { f = 1 } END { exit f ? 0 : 1 }'; then
      printf '%s\tnot-covered\thost %s has no row for the gate %s, which %s is never covered without\n' \
        "$j" "$(lpv_safe "$host")" "$required" "$j"
    else
      printf '%s\tcovered\tby %s (host %s) at %s on %s, list %s\n' "$j" "$(lpv_safe "$creator")" \
        "$(lpv_safe "$host")" "$(lpv_safe "$created")" "$(lpv_safe "$sha")" "$(lpv_safe "$hash")"
    fi
  done
  return 0
}

# ---- decide ----------------------------------------------------------------

# lpv_get <out> <path> — one `gh api` GET into <out>. Its output is used only
# when gh exits 0: a failed call's stdout is never read as an answer.
lpv_get() {
  local out="$1" path="$2"
  if ! gh api "$path" >"$out.raw" 2>"$out.err"; then
    rm -f "$out.raw"
    return 1
  fi
  mv "$out.raw" "$out"
}

lpv_decide() {
  local event="" repo="" sha="" list="" jobs="" output="" author="" head_repo="" deadline=300 interval=10
  while [ $# -gt 0 ]; do
    case "$1" in
      --event) event="${2-}"; shift 2 ;;
      --repo) repo="${2-}"; shift 2 ;;
      --sha) sha="${2-}"; shift 2 ;;
      --list) list="${2-}"; shift 2 ;;
      --jobs) jobs="${2-}"; shift 2 ;;
      --output) output="${2-}"; shift 2 ;;
      --author) author="${2-}"; shift 2 ;;
      --head-repo) head_repo="${2-}"; shift 2 ;;
      --deadline) deadline="${2-}"; shift 2 ;;
      --interval) interval="${2-}"; shift 2 ;;
      *) lpv_usage "decide: unknown argument '$1'" ;;
    esac
  done
  [ -n "$repo" ] && [ -n "$sha" ] && [ -n "$list" ] && [ -n "$jobs" ] && [ -n "$output" ] ||
    lpv_usage "decide needs --repo, --sha, --list, --jobs and --output"
  case "$deadline$interval" in *[!0-9]* | '') lpv_usage "decide: --deadline and --interval are whole seconds" ;; esac
  [ "$interval" -ge 1 ] || lpv_usage "decide: --interval is at least 1"
  local j
  for j in $jobs; do lpv_check_of "$j" >/dev/null || lpv_usage "decide: unknown job '$j'"; done

  local tmp verdicts start=$SECONDS rc target="$sha" judge_args=()
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/lpv.XXXXXX") || lpv_usage "decide: mktemp failed"
  # shellcheck disable=SC2064  # expand $tmp now
  trap "rm -rf '$tmp'" EXIT
  verdicts="$tmp/verdicts"

  case "$event" in
    pull_request)
      judge_args=(--author "$author" --head-repo "$head_repo" --base-repo "$repo")
      ;;
    push)
      # The merged PR behind the pushed commit, and its final head.
      local pr
      if ! lpv_get "$tmp/pulls.json" "repos/$repo/commits/$sha/pulls"; then
        lpv_all "$jobs" not-covered "the PRs of $(lpv_safe "$sha") could not be read (GET commits/<sha>/pulls failed)" >"$verdicts"
      elif ! pr=$(jq -r --arg s "$sha" '
            if type != "array" then error("not an array") else . end
            | [ .[] | select(.merged_at != null and .merge_commit_sha == $s) ] | first
            | if . == null then "NONE"
              else [ .user.login, .head.repo.full_name, .head.sha ]
                   | map(if . == null or . == "" then "-" else tostring end) | @tsv end' \
            "$tmp/pulls.json" 2>/dev/null); then
        lpv_all "$jobs" not-covered "the PRs of $(lpv_safe "$sha") could not be read as a JSON array" >"$verdicts"
      elif [ "$pr" = NONE ]; then
        lpv_all "$jobs" not-covered "no merged PR has $(lpv_safe "$sha") as its merge commit (a direct push runs in full)" >"$verdicts"
      else
        local landed attested
        IFS=$'\t' read -r author head_repo target <<<"$pr"
        if ! lpv_get "$tmp/landed.json" "repos/$repo/git/commits/$sha" ||
          ! landed=$(jq -er '.tree.sha | strings' "$tmp/landed.json" 2>/dev/null) ||
          ! lpv_get "$tmp/attested.json" "repos/$repo/git/commits/$target" ||
          ! attested=$(jq -er '.tree.sha | strings' "$tmp/attested.json" 2>/dev/null); then
          lpv_all "$jobs" not-covered "the trees of $(lpv_safe "$sha") and the PR head $(lpv_safe "$target") could not be read" >"$verdicts"
        else
          judge_args=(--author "$author" --head-repo "$head_repo" --base-repo "$repo"
            --landed-tree "$landed" --attested-tree "$attested")
        fi
      fi
      deadline=0
      ;;
    *) lpv_usage "decide: --event is pull_request or push, not '$event'" ;;
  esac

  # Nothing can cover a job no host covers in full: do not wait for it.
  local waitable=""
  for j in $jobs; do
    if lpv_coverable "$list" "$j" 2>/dev/null; then waitable="$waitable $j"; fi
  done

  local polls=0
  if [ ! -s "$verdicts" ] && [ -z "$waitable" ]; then
    lpv_all "$jobs" not-covered "no host in the base ref's covered-gate list covers every gate of it, so no status can" >"$verdicts"
  fi
  while [ ! -s "$verdicts" ]; do
    polls=$((polls + 1))
    rc=0
    if lpv_get "$tmp/statuses.json" "repos/$repo/commits/$target/statuses?per_page=100"; then
      "$BASH" "$LPV_DIR/local-preflight-verify.sh" judge --list "$list" --statuses "$tmp/statuses.json" \
        --sha "$target" --jobs "$jobs" ${judge_args[@]+"${judge_args[@]}"} >"$tmp/judged" || rc=$?
    else
      lpv_all "$jobs" not-covered "GET commits/<sha>/statuses failed: $(head -c 200 "$tmp/statuses.json.err" | LC_ALL=C tr -cd 'A-Za-z0-9 ._:/()-')" >"$tmp/judged"
      rc=3
    fi
    if [ "$rc" -ne 0 ] && [ "$rc" -ne 3 ]; then
      lpv_all "$jobs" not-covered "the verifier could not judge (exit $rc)" >"$tmp/judged"
    fi
    # Wait only while nothing has been decided: no status yet, or no answer.
    # Every other verdict, covered or not, is final.
    if [ "$rc" -eq 3 ] && [ $((SECONDS - start)) -lt "$deadline" ]; then
      sleep "$interval"
      continue
    fi
    mv "$tmp/judged" "$verdicts"
  done

  local elapsed=$((SECONDS - start)) verdict why key value out=""
  for j in $jobs; do
    verdict=$(awk -F '\t' -v j="$j" '$1 == j { print $2; exit }' "$verdicts")
    why=$(awk -F '\t' -v j="$j" '$1 == j { print $3; exit }' "$verdicts")
    key=$(printf '%s' "$j" | tr - _)
    if [ "$verdict" = covered ]; then
      value=covered
      echo "::notice title=local-preflight: $j skipped::$j is covered $why. Decided after ${elapsed}s, $polls poll(s)."
    else
      value=not-covered
      echo "::notice title=local-preflight: $j runs::$j is not covered: ${why:-the verifier printed no verdict for it}. Decided after ${elapsed}s, $polls poll(s); $j runs on GitHub."
    fi
    out="$out$key=$value"$'\n'
  done
  printf '%s' "$out" >>"$output" || { echo "local-preflight-verify: cannot write $output" >&2; exit 2; }
  return 0
}

case "${1:-}" in
  judge) shift; lpv_judge "$@"; exit $? ;;
  decide) shift; lpv_decide "$@"; exit $? ;;
  *) lpv_usage "the first argument is judge or decide" ;;
esac
