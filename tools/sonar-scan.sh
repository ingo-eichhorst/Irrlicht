#!/usr/bin/env bash
# sonar-scan.sh — scan this repo with SonarScanner on this machine and publish
# the result to SonarQube Cloud (sonarcloud.io), then report how many issues
# are open (#2352). No GitHub check scans this repo, and SonarQube Cloud's own
# automatic analysis is switched off for the project: while it is on, the
# server refuses a scan from here. So findings are as old as the last run of
# this script. tools/sonarqube-report.sh reads them.
#
# Usage:
#   tools/sonar-scan.sh           # scan origin/main, publish it as Sonar's `main`
#   tools/sonar-scan.sh --trial   # scan HEAD under a throwaway Sonar branch name,
#                                 # then delete that Sonar branch
#
# A run scans a fresh clone in a temporary directory, never the working tree:
# uncommitted and ignored files are not part of it. It takes about two minutes.
#
# --trial proves that a scan and its server-side task succeed, and nothing about
# the findings: SonarQube Cloud answers 403 for the results of any branch but
# `main` on this project's plan (measured 2026-12-28).
#
# The scanned commit must carry sonar-project.properties, which holds the
# exclusions. Without it the lint fixtures and 808 shell:S7679 findings would
# be published as open issues, so the script refuses.
#
# Needs, from the main checkout's .env (see .env.example) or exported:
#   SONAR_TOKEN          reaches the scanner through its environment and curl
#                        through a config on stdin: never on a command line. It
#                        is cut out of any scanner output printed here.
#   SONAR_ORGANIZATION, SONAR_PROJECT_KEY
# Optional: SONAR_SCAN_DEADLINE_SECS (default 900) and SONAR_SCAN_POLL_SECS
# (default 5) bound the wait for the server-side task.
#
# The scanner is pinned by version and SHA-256 and brings its own Java. The
# archive is downloaded once to ~/.cache/irrlicht/sonar-scanner; every run
# checks its sum and unpacks it afresh into its temporary directory there.
#
# Exit: 0 published (or the trial succeeded and its branch is gone), 1 something
# failed on the way, 2 nothing was started: usage, a missing setting or tool, or
# a commit without sonar-project.properties.
#
# tools/lib/sonar-scan_test.sh drives every failure below against stubs.
set -euo pipefail

SCANNER_VERSION=8.5.0.16571
SCANNER_PLATFORM=macosx-aarch64
# From sonar-scanner-cli-<version>-<platform>.zip.sha256 next to the download.
# A new version needs both lines changed.
SCANNER_SHA256=b4470a59d7705ac6283caf50664afc45f58a3226eb3e5eef3a782c371e63bd57
SCANNER_NAME="sonar-scanner-cli-${SCANNER_VERSION}-${SCANNER_PLATFORM}.zip"
SCANNER_URL="https://binaries.sonarsource.com/Distribution/sonar-scanner-cli/${SCANNER_NAME}"
SONAR_HOST=https://sonarcloud.io
PROPERTIES=sonar-project.properties

say() { printf 'sonar-scan: %s\n' "$*"; }
fail() { printf 'sonar-scan: FAILED: %s\n' "$*" >&2; exit 1; }
refuse() { printf 'sonar-scan: refused, nothing was scanned: %s\n' "$*" >&2; exit 2; }

TRIAL=0
case "$#:${1:-}" in
  0:) ;;
  1:--trial) TRIAL=1 ;;
  *) echo "usage: tools/sonar-scan.sh [--trial]" >&2; exit 2 ;;
esac

cd "$(dirname "${BASH_SOURCE[0]}")/.."
# .env is gitignored and lives in the main checkout only, so a worktree has to
# look there: the directory that holds the shared .git.
GIT_DIR_SHARED=$(git rev-parse --path-format=absolute --git-common-dir) ||
  refuse "$PWD is not a git checkout"
ENV_FILE="$(dirname "$GIT_DIR_SHARED")/.env"
if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck disable=SC1090  # a local file, absent in CI
  source "$ENV_FILE"
  set +a
fi
for setting in SONAR_TOKEN SONAR_ORGANIZATION SONAR_PROJECT_KEY; do
  [[ -n "${!setting:-}" ]] ||
    refuse "$setting is not set (put it in $ENV_FILE, see .env.example)"
done
DEADLINE_SECS="${SONAR_SCAN_DEADLINE_SECS:-900}"
POLL_SECS="${SONAR_SCAN_POLL_SECS:-5}"
for seconds in "$DEADLINE_SECS" "$POLL_SECS"; do
  [[ "$seconds" =~ ^[0-9]+$ ]] || refuse "not a number of seconds: $seconds"
done

for tool in curl jq shasum unzip; do
  command -v "$tool" >/dev/null || refuse "'$tool' is not on PATH"
done
[[ "$(uname -s)-$(uname -m)" == Darwin-arm64 ]] ||
  refuse "the pinned scanner runs on macOS arm64 only, this is $(uname -s)-$(uname -m)"

if [[ $TRIAL -eq 1 ]]; then
  COMMIT=$(git rev-parse --verify 'HEAD^{commit}') || refuse "HEAD names no commit"
  WHAT="HEAD (${COMMIT:0:9})"
else
  git fetch --quiet origin main || refuse "could not fetch origin/main"
  COMMIT=$(git rev-parse --verify 'refs/remotes/origin/main^{commit}') ||
    refuse "origin/main names no commit"
  WHAT="origin/main (${COMMIT:0:9})"
fi
git cat-file -e "${COMMIT}:${PROPERTIES}" 2>/dev/null ||
  refuse "$WHAT has no $PROPERTIES, so its exclusions would not apply"

# ── Clean-up ─────────────────────────────────────────────────────────────
TMP=""
SONAR_BRANCH=""   # the trial's Sonar branch, once a scan may have created it
TASK=none         # the server-side task: none, open, failed or processed
REPORT=""         # the file in which the scanner names that task

# api_request <api path> [curl argument...]: the token goes in through curl's
# config on stdin, written by a shell builtin, so no command line carries it.
api_request() {
  local path=$1
  shift
  printf 'header = "Authorization: Bearer %s"\n' "$SONAR_TOKEN" |
    curl --silent --show-error --max-time 60 --config - "$@" "${SONAR_HOST}/api/${path}"
}

# delete_sonar_branch: returns 1 when the trial's branch is, or may still
# become, part of the project. "Not found" is the expected answer only when the
# server never processed a scan.
delete_sonar_branch() {
  local http
  # A scanner that fails or is interrupted can have uploaded its report before.
  if [[ "$TASK" == none && -f "$REPORT" ]]; then TASK=open; fi
  http=$(api_request project_branches/delete --request POST --output /dev/null \
    --write-out '%{http_code}' --data-urlencode "project=${SONAR_PROJECT_KEY}" \
    --data-urlencode "branch=${SONAR_BRANCH}") || http="no answer"
  case "$TASK:$http" in
    *:204)
      say "deleted the Sonar branch $SONAR_BRANCH"
      return 0
      ;;
    none:404 | failed:404)
      say "there is no Sonar branch $SONAR_BRANCH to delete"
      return 0
      ;;
    open:404)
      printf 'sonar-scan: FAILED: the server may still create the Sonar branch %s: look for it later and delete it\n' \
        "$SONAR_BRANCH" >&2
      ;;
    *)
      printf 'sonar-scan: FAILED: could not delete the Sonar branch %s (HTTP %s): delete it by hand\n' \
        "$SONAR_BRANCH" "$http" >&2
      ;;
  esac
  return 1
}

clean_up() {
  local status=$?
  trap - EXIT
  if [[ -n "$SONAR_BRANCH" ]] && ! delete_sonar_branch && [[ $status -eq 0 ]]; then
    status=1
  fi
  [[ -z "$TMP" ]] || rm -rf "$TMP"
  exit "$status"
}
trap clean_up EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# Not under $TMPDIR: for every file it scans, the scanner lists each directory
# above it. With 360,400 entries in $TMPDIR it had not got past "Preprocessing
# files" after ten minutes (measured 2026-12-28).
CACHE="$HOME/.cache/irrlicht/sonar-scanner"
mkdir -p "$CACHE" || fail "could not make $CACHE"
TMP=$(mktemp -d "$CACHE/run.XXXXXX") || fail "could not make a temporary directory"

# ── Scanner ──────────────────────────────────────────────────────────────
ARCHIVE="$CACHE/$SCANNER_NAME"
sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }

if [[ ! -f "$ARCHIVE" ]]; then
  say "downloading $SCANNER_NAME"
  curl --fail --silent --show-error --location --proto '=https' --max-time 600 \
    --output "$TMP/download.zip" "$SCANNER_URL" || fail "could not download $SCANNER_URL"
  sum=$(sha256_of "$TMP/download.zip")
  [[ "$sum" == "$SCANNER_SHA256" ]] ||
    fail "wrong checksum: $SCANNER_URL has $sum, pinned is $SCANNER_SHA256; not kept, not unpacked"
  mv "$TMP/download.zip" "$ARCHIVE"
fi
# Unpack a private copy, so that what was checked is what gets unpacked.
cp "$ARCHIVE" "$TMP/scanner.zip"
sum=$(sha256_of "$TMP/scanner.zip")
[[ "$sum" == "$SCANNER_SHA256" ]] ||
  fail "wrong checksum: $ARCHIVE has $sum, pinned is $SCANNER_SHA256; not unpacked, delete it to download it again"
unzip -q "$TMP/scanner.zip" -d "$TMP/scanner" || fail "could not unpack $ARCHIVE"
SCANNER="$TMP/scanner/sonar-scanner-${SCANNER_VERSION}-${SCANNER_PLATFORM}/bin/sonar-scanner"
[[ -x "$SCANNER" ]] || fail "$ARCHIVE holds no bin/sonar-scanner"

# ── Scan ─────────────────────────────────────────────────────────────────
SOURCE="$TMP/source"
REPORT="$SOURCE/.scannerwork/report-task.txt"
git clone --quiet --no-checkout "$GIT_DIR_SHARED" "$SOURCE" || fail "could not clone the repository"
git -C "$SOURCE" checkout --quiet --detach "$COMMIT" || fail "could not check out $WHAT in the clone"

scanner_args=(
  "-Dsonar.host.url=${SONAR_HOST}"
  "-Dsonar.organization=${SONAR_ORGANIZATION}"
  "-Dsonar.projectKey=${SONAR_PROJECT_KEY}"
  "-Dsonar.sources=."
)
if [[ $TRIAL -eq 1 ]]; then
  SONAR_BRANCH="trial-${COMMIT:0:9}-$$"
  scanner_args+=("-Dsonar.branch.name=${SONAR_BRANCH}")
  say "scanning $WHAT as the throwaway Sonar branch $SONAR_BRANCH"
else
  say "scanning $WHAT as Sonar's main"
fi

# print_log: the scanner's output from stdin, without the token.
print_log() {
  local line
  while IFS= read -r line; do
    printf '    %s\n' "${line//"$SONAR_TOKEN"/<token>}"
  done
}

LOG="$TMP/scanner.log"
scan_status=0
(
  cd "$SOURCE"
  export SONAR_TOKEN SONAR_USER_HOME="$CACHE/home"
  exec nice -n 10 "$SCANNER" "${scanner_args[@]}"
) >"$LOG" 2>&1 </dev/null || scan_status=$?
if [[ $scan_status -ne 0 ]]; then
  # The reason first: a Java stack trace pushes it out of the last lines.
  {
    say "the scanner's errors, warnings and causes:"
    grep -E '^([0-9:.]+ )?(ERROR|WARN)( |$)|^Exception in thread |^[[:space:]]*Caused by:' "$LOG" | print_log ||
      say "the scanner named no error, no warning and no cause"
    say "its last lines:"
    tail -n 30 "$LOG" | print_log
  } >&2
  fail "the scan of $WHAT ended with exit $scan_status (its output is above)"
fi

# ── Server-side task ─────────────────────────────────────────────────────
TASK=open
TASK_ID=$(sed -n 's/^ceTaskId=//p' "$REPORT" 2>/dev/null) || TASK_ID=""
[[ "$TASK_ID" =~ ^[A-Za-z0-9_-]+$ ]] ||
  fail "unreadable answer: the scanner reported success but named no server task"

say "scan uploaded, waiting for the server-side task"
wait_started=$SECONDS
while :; do
  answer=$(api_request "ce/task?id=${TASK_ID}" --fail --retry 3) ||
    fail "unreadable answer: could not read the state of server task $TASK_ID"
  state=$(jq -er '.task.status | strings' <<<"$answer" 2>/dev/null) ||
    fail "unreadable answer: server task $TASK_ID came back without a state"
  waited=$((SECONDS - wait_started))
  case "$state" in
    SUCCESS)
      TASK=processed
      break
      ;;
    PENDING | IN_PROGRESS) ;;
    FAILED | CANCELED)
      TASK=failed
      reason=$(jq -r '.task.errorMessage // "no reason given"' <<<"$answer")
      fail "server task $TASK_ID ended as $state: $reason"
      ;;
    *) fail "unreadable answer: server task $TASK_ID has the unknown state '$state'" ;;
  esac
  [[ $waited -lt $DEADLINE_SECS ]] ||
    fail "server task $TASK_ID is still $state after ${waited} s, no longer waiting"
  sleep "$POLL_SECS"
done

if [[ $TRIAL -eq 1 ]]; then
  say "trial succeeded: $WHAT was scanned and the server processed it. Its findings cannot be read on this plan."
  exit 0
fi

query="issues/search?organization=${SONAR_ORGANIZATION}&componentKeys=${SONAR_PROJECT_KEY}&resolved=false&ps=1"
answer=$(api_request "$query" --fail --retry 3) ||
  fail "unreadable answer: $WHAT is published, but the number of open issues could not be read"
open=$(jq -er '.paging.total | numbers' <<<"$answer" 2>/dev/null) ||
  fail "unreadable answer: $WHAT is published, but the issue search came back without a total"
say "$WHAT is published. Open issues: $open"
