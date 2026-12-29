#!/usr/bin/env bash
# codescene-scan.sh — have CodeScene analyse `main` now, wait for the result,
# and print the code health score and the files it would refactor first. Run by
# hand, now and then (owner decision 2026-12-29): CodeScene checks no pull request
# here. README's badge shows the same score, read on each push to `main`.
#
# Usage:
#   tools/codescene-scan.sh
#
# Unlike tools/sonar-scan.sh, nothing is scanned on this machine. CodeScene
# fetches the repository and computes the score on its own servers, so local
# commits play no part. The API reports scores per file, not the lines or rules
# behind them: for those, open the page this script prints, or run
# /ir:sonarqube-report.
#
# Needs, exported or from the main checkout's .env (see .env.example):
#   CODESCENE_API_TOKEN  a token that may start an analysis, not only read one.
#                        It reaches curl through a config on stdin, never on a
#                        command line, and is in no output of this script.
# Optional: CODESCENE_PROJECT_ID (default 82148, this repo's project), and
# CODESCENE_SCAN_DEADLINE_SECS (default 900) and CODESCENE_SCAN_POLL_SECS
# (default 30), which bound the wait. The deadline is checked after each look at
# the server, and one look can take two minutes when the server is slow.
#
# CodeScene's API documentation does not say what the answer to the start holds,
# so this script does not look for an id in it. The result is the first analysis
# with another id than the latest one before the start. An analysis that was
# already running, or that CodeScene started by itself in between, can be taken
# for it, so do not start a second run while one may still be going. CodeScene
# advises against starting analyses continuously while its own schedule is on:
# put this in no loop and in no CI job.
#
# Exit: 0 a new analysis is done and printed, 1 something failed on the way or
# no new analysis came in time, 2 nothing was started: usage, a missing or
# unusable setting or tool, or the latest analysis could not be read.
#
# tools/lib/codescene-scan_test.sh drives the failures below against a stub.
set -euo pipefail
export LC_ALL=C   # else printf wants 9,41 for 9.41 on a German host

say() { printf 'codescene-scan: %s\n' "$*"; }
fail() { printf 'codescene-scan: FAILED: %s\n' "$*" >&2; exit 1; }
refuse() { printf 'codescene-scan: refused, nothing was started: %s\n' "$*" >&2; exit 2; }

[[ $# -eq 0 ]] || { echo "usage: tools/codescene-scan.sh" >&2; exit 2; }

cd "$(dirname "${BASH_SOURCE[0]}")/.."
# .env is gitignored and lives in the main checkout only, so a worktree has to
# look there: the directory that holds the shared .git.
GIT_DIR_SHARED=$(git rev-parse --path-format=absolute --git-common-dir) ||
  refuse "$PWD is not a git checkout"
ENV_FILE="$(dirname "$GIT_DIR_SHARED")/.env"
exported_token="${CODESCENE_API_TOKEN:-}"
if [[ -f "$ENV_FILE" ]]; then
  # shellcheck disable=SC1090  # a local file, absent in CI
  source "$ENV_FILE"
fi
# The empty line of .env.example must not hide an exported token.
CODESCENE_API_TOKEN="${CODESCENE_API_TOKEN:-$exported_token}"
[[ -n "$CODESCENE_API_TOKEN" ]] ||
  refuse "CODESCENE_API_TOKEN is not set (put it in $ENV_FILE, see .env.example)"
CODESCENE_PROJECT_ID="${CODESCENE_PROJECT_ID:-82148}"
[[ "$CODESCENE_PROJECT_ID" =~ ^[0-9]+$ ]] ||
  refuse "CODESCENE_PROJECT_ID is not a number: $CODESCENE_PROJECT_ID"
export CODESCENE_API_TOKEN CODESCENE_PROJECT_ID   # for codescene-report.sh
DEADLINE_SECS="${CODESCENE_SCAN_DEADLINE_SECS:-900}"
POLL_SECS="${CODESCENE_SCAN_POLL_SECS:-30}"
for seconds in "$DEADLINE_SECS" "$POLL_SECS"; do
  [[ "$seconds" =~ ^[0-9]+$ ]] || refuse "not a number of seconds: $seconds"
done
for tool in curl jq; do
  command -v "$tool" >/dev/null || refuse "'$tool' is not on PATH"
done

PAGE="https://codescene.io/projects/${CODESCENE_PROJECT_ID}"
# The whole codebase, the number on CodeScene's dashboard and in README's badge.
# codescene-badge.yml says why it is not `current_score`.
SCORE=.high_level_metrics.code_health_weighted_average_current

# analysis_id <answer>: the analysis' id, or a failure when it carries none.
analysis_id() { jq -er '.id | numbers, strings | tostring | select(. != "")' <<<"$1" 2>/dev/null; }

# ── Start ────────────────────────────────────────────────────────────────
before=$(tools/codescene-report.sh analyses/latest) ||
  refuse "could not read the latest analysis (the reason is above)"
before_id=$(analysis_id "$before") ||
  refuse "unreadable answer: the latest analysis came back without an id"

# The answer's body, then its status on a line of its own.
answer=$(printf 'header = "Authorization: Bearer %s"\n' "$CODESCENE_API_TOKEN" |
  curl --silent --show-error --max-time 60 --config - --request POST \
    --header 'Content-Type: application/json' --write-out '\n%{http_code}' \
    "https://api.codescene.io/v2/projects/${CODESCENE_PROJECT_ID}/run-analysis") ||
  fail "no answer to the start of an analysis: it may or may not run, see $PAGE"
http=${answer##*$'\n'}
if [[ ! "$http" =~ ^2[0-9][0-9]$ ]]; then
  reason=${answer%$'\n'*}
  reason=${reason//"$CODESCENE_API_TOKEN"/<token>}
  hint=""
  # Reading worked a moment ago with the same token.
  case "$http" in 401 | 403) hint=" The token can read; it may lack the right to start an analysis." ;; esac
  fail "CodeScene did not start an analysis (HTTP $http): ${reason:0:300}$hint"
fi

# ── Wait ─────────────────────────────────────────────────────────────────
say "started an analysis, waiting for one newer than $before_id"
wait_started=$SECONDS
while :; do
  latest=$(tools/codescene-report.sh analyses/latest) ||
    fail "could not read the latest analysis (the reason is above); the new one may still run, see $PAGE"
  id=$(analysis_id "$latest") ||
    fail "unreadable answer: the latest analysis came back without an id"
  # Assumed, not documented: a new analysis without a score is not finished yet.
  if [[ "$id" != "$before_id" ]] && score=$(jq -er "$SCORE | numbers" <<<"$latest" 2>/dev/null); then
    break
  fi
  waited=$((SECONDS - wait_started))
  [[ $waited -lt $DEADLINE_SECS ]] ||
    fail "no finished analysis newer than $before_id after ${waited} s, no longer waiting: it still runs or it failed, see $PAGE"
  sleep "$POLL_SECS"
done

# ── Result ───────────────────────────────────────────────────────────────
say "analysis $id is done (the one before was $before_id): $PAGE/jobs/$id/results"
printf 'codescene-scan: code health of main: %.2f of 10\n' "$score"

# Every page, and every row needs a path and a score: a list that lost some would
# look complete.
targets=""
page=1
while :; do
  answer=$(tools/codescene-report.sh "analyses/${id}/technical-debt?refactoring_targets=true&page_size=200&page=${page}") ||
    fail "could not read the files to refactor (the reason is above)"
  pages=$(jq -er '.max_pages // 1 | numbers' <<<"$answer" 2>/dev/null) ||
    fail "unreadable answer: page $page of the files to refactor is no list"
  targets+=$answer
  [[ $page -lt $pages ]] || break
  page=$((page + 1))
done
rows=$(jq -ser '
  [.[].result | arrays[] | {
    path: ((.file // .path // .name) | strings),
    score: ((.code_health_score // .score) | numbers)}] as $rows
  | if all(.[]; .result | type == "array") and ($rows | length) == ([.[].result[]] | length)
    then $rows else error("a row lacks a field") end
  | sort_by(.score) | "\(length)", (.[:10][] | "\(.score)\t\(.path)")' <<<"$targets" 2>/dev/null) ||
  fail "unreadable answer: the files to refactor came back without a path or a score each"
count=${rows%%$'\n'*}
if [[ "$count" -eq 0 ]]; then
  say "CodeScene names no file to refactor"
  exit 0
fi
say "files CodeScene would refactor first, lowest score on top (up to 10 of $count):"
while IFS=$'\t' read -r file_score path; do
  printf '  %5.2f  %s\n' "$file_score" "$path"
done <<<"${rows#*$'\n'}"
