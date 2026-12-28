#!/usr/bin/env bash
# sonar-scan_test.sh — drives tools/sonar-scan.sh (#2352) against a stub curl
# and a stub scanner, without network. Each way a scan can fail is a case here:
# it must end non-zero, say its own message, and leave nothing behind. The last
# case runs tools/sonarqube-report.sh, which has to keep the token off curl's
# command line too.
#
# Every case runs a copy of the script in a throwaway clone with its own HOME,
# under `env -i` and a pinned PATH, so the real .env, the real scanner cache and
# sonarcloud.io cannot be reached. The stub curl exits 64 on a call it does not
# model. The pinned checksum cannot match a stub archive, so the copy gets the
# stub's sum in its place; the two checksum cases keep the real pin.
#
# SONAR_SCAN_TEST_SCRIPT=<path> tests that script instead of tools/sonar-scan.sh,
# and SONAR_REPORT_TEST_SCRIPT=<path> that one instead of
# tools/sonarqube-report.sh, for trying a mutation without touching the tree.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="${SONAR_SCAN_TEST_SCRIPT:-$REPO_ROOT/tools/sonar-scan.sh}"
REPORT_SCRIPT="${SONAR_REPORT_TEST_SCRIPT:-$REPO_ROOT/tools/sonarqube-report.sh}"
TOKEN='stub-token-5d1f0c'
VERSION_DIR=sonar-scanner-8.5.0.16571-macosx-aarch64
ARCHIVE_NAME=sonar-scanner-cli-8.5.0.16571-macosx-aarch64.zip

fails=0
pass() { printf 'PASS: %s\n' "$1"; }
fail() {
    printf 'FAIL: %s\n' "$1"
    [[ $# -gt 1 ]] && printf '      %s\n' "$2"
    fails=$((fails + 1))
}
assert_eq() { if [[ "$1" == "$2" ]]; then pass "$3"; else fail "$3" "expected [$2] got [$1]"; fi; }
assert_has() {
    case "$1" in
        *"$2"*) pass "$3" ;;
        *) fail "$3" "expected [$2] in: $1" ;;
    esac
}
assert_lacks() {
    case "$1" in
        *"$2"*) fail "$3" "did not expect [$2] in: $1" ;;
        *) pass "$3" ;;
    esac
}

for tool in git jq zip unzip shasum; do
    command -v "$tool" >/dev/null || { echo "FAIL: sonar-scan_test needs '$tool' on PATH"; exit 1; }
done
for script in "$SCRIPT" "$REPORT_SCRIPT"; do
    [[ -f "$script" ]] || { echo "FAIL: $script is missing"; exit 1; }
done
WORK="$(mktemp -d)" || { echo "FAIL: mktemp failed"; exit 1; }
trap 'rm -rf "$WORK"' EXIT

# ── Stubs ────────────────────────────────────────────────────────────────
BIN="$WORK/bin"
mkdir -p "$BIN"
for tool in git jq unzip shasum; do ln -s "$(command -v "$tool")" "$BIN/$tool"; done

cat >"$BIN/uname" <<'EOF'
#!/bin/sh
case "$1" in -s) echo "${STUB_OS:-Darwin}" ;; -m) echo arm64 ;; *) exit 64 ;; esac
EOF

# curl: logs its argv and answers from the case's world directory ($STUB).
#   $STUB/archive            the file the scanner download delivers
#   $STUB/task-1, task-2 …   successive answers for the server task; the last
#                            one repeats
#   $STUB/issues             the issue search's answer
#   $STUB/delete-status      HTTP status of the branch deletion
# An answer of the single word DOWN makes that call fail like a dead server.
cat >"$BIN/curl" <<'EOF'
#!/bin/sh
printf 'curl %s\n' "$*" >>"$STUB/calls"
for url; do :; done
case "$url" in
  https://binaries.sonarsource.com/*)
    while [ "$1" != --output ]; do shift; done
    [ -f "$STUB/archive" ] || exit 22
    cp "$STUB/archive" "$2"
    exit 0 ;;
esac
cat >>"$STUB/config"
answer() {
  [ "$(cat "$1")" != DOWN ] || { echo 'curl: (22) stub: server error' >&2; exit 22; }
  cat "$1"
}
case "$url" in
  https://sonarcloud.io/api/ce/task\?id=task-7)
    n=$(($(cat "$STUB/task-reads" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$STUB/task-reads"
    while [ ! -f "$STUB/task-$n" ] && [ "$n" -gt 1 ]; do n=$((n - 1)); done
    answer "$STUB/task-$n" ;;
  https://sonarcloud.io/api/issues/search\?*) answer "$STUB/issues" ;;
  https://sonarcloud.io/api/project_branches/delete) cat "$STUB/delete-status" ;;
  *) echo "UNMODELED $url" >>"$STUB/calls"; exit 64 ;;
esac
EOF

# The scanner inside the stub archive: records what it was given and what it was
# pointed at. $STUB/scanner-fails makes it fail, printing the token on purpose,
# with the reason far above the last lines of its output;
# $STUB/fails-after-upload makes it fail with a server task named already;
# $STUB/no-report makes it succeed without naming one.
mkdir -p "$WORK/archive/$VERSION_DIR/bin"
cat >"$WORK/archive/$VERSION_DIR/bin/sonar-scanner" <<'EOF'
#!/bin/sh
printf 'scanner %s\n' "$*" >>"$STUB/calls"
printf '%s' "$SONAR_TOKEN" >"$STUB/scanner-token"
git rev-parse HEAD >"$STUB/scanned-commit"
ls >"$STUB/scanned-files"
pwd >"$STUB/scanned-in"
if [ -f "$STUB/scanner-fails" ]; then
  echo '10:00:00.000 INFO  Scanner configuration file: stub'
  echo '10:00:01.000 WARN  the stub is slow today'
  echo "10:00:02.000 ERROR no analysis for you, token $SONAR_TOKEN"
  echo 'Exception in thread "main" java.lang.IllegalStateException: stub wrapper'
  echo "Caused by: java.net.ConnectException: stub refused $SONAR_TOKEN"
  i=0
  while [ $((i += 1)) -le 40 ]; do echo "	at stub.Frame$i(Stub.java)"; done
  exit 3
fi
mkdir .scannerwork
[ -f "$STUB/no-report" ] || printf 'projectKey=k\nceTaskId=task-7\n' >.scannerwork/report-task.txt
[ ! -f "$STUB/fails-after-upload" ] || exit 4
EOF
chmod +x "$BIN/curl" "$BIN/uname" "$WORK/archive/$VERSION_DIR/bin/sonar-scanner"
(cd "$WORK/archive" && zip -qr "$WORK/scanner.zip" "$VERSION_DIR") || { echo "FAIL: zip failed"; exit 1; }
STUB_SUM=$(shasum -a 256 "$WORK/scanner.zip" | cut -d' ' -f1)
PIN=$(sed -n 's/^SCANNER_SHA256=//p' "$SCRIPT")
[[ ${#PIN} -eq 64 ]] || { echo "FAIL: found no pinned checksum in $SCRIPT"; exit 1; }
sed "s/^SCANNER_SHA256=.*/SCANNER_SHA256=$STUB_SUM/" "$SCRIPT" >"$WORK/script-stub-sum"

# ── Worlds ───────────────────────────────────────────────────────────────
g() { git -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }

# new_world: a fresh origin, a main checkout with .env and a linked worktree
# that runs the script. The worktree is one commit ahead of origin/main and has
# an uncommitted file, so scanning the wrong thing shows.
new_world() {
    W="$WORK/world-$((++worlds))"
    STUB="$W/stub"
    mkdir -p "$STUB" "$W/home" "$W/tmp"
    {
        g init -q -b main "$W/seed"
        mkdir "$W/seed/tools"
        cp "$WORK/script-stub-sum" "$W/seed/tools/sonar-scan.sh"
        chmod +x "$W/seed/tools/sonar-scan.sh"
        echo '# exclusions' >"$W/seed/sonar-project.properties"
        [[ "${1:-}" != no-properties ]] || rm "$W/seed/sonar-project.properties"
        g -C "$W/seed" add -A && g -C "$W/seed" commit -qm base
        g clone -q --bare "$W/seed" "$W/origin.git"
        g clone -q "$W/origin.git" "$W/main"
        g -C "$W/main" worktree add -q -b work "$W/tree"
        echo ahead >"$W/tree/only-on-head"
        g -C "$W/tree" add -A && g -C "$W/tree" commit -qm ahead
        echo dirty >"$W/tree/uncommitted"
        # origin/main moves on, so only a run that fetches scans its tip.
        echo later >"$W/seed/only-on-origin"
        g -C "$W/seed" add -A && g -C "$W/seed" commit -qm later
        g -C "$W/seed" push -q "$W/origin.git" main
    } >"$W/setup.log" 2>&1 || { echo "FAIL: world setup failed"; cat "$W/setup.log"; exit 1; }
    printf 'SONAR_TOKEN=%s\nSONAR_ORGANIZATION=org\nSONAR_PROJECT_KEY=key\n' "$TOKEN" >"$W/main/.env"
    cp "$WORK/scanner.zip" "$STUB/archive"
    echo '{"task":{"status":"PENDING"}}' >"$STUB/task-1"
    echo '{"task":{"status":"SUCCESS"}}' >"$STUB/task-2"
    echo '{"paging":{"total":42},"issues":[]}' >"$STUB/issues"
    printf 204 >"$STUB/delete-status"
    : >"$STUB/calls"
}
worlds=0

# run [argument...]: runs the script in the worktree. Sets OUT, RC and CALLS.
run() {
    OUT=$(cd "$W/tree" && env -i HOME="$W/home" TMPDIR="$W/tmp" PATH="$BIN:/usr/bin:/bin" \
        STUB="$STUB" STUB_OS="${STUB_OS:-Darwin}" SONAR_SCAN_POLL_SECS=0 \
        SONAR_SCAN_DEADLINE_SECS="${DEADLINE:-60}" /bin/bash tools/sonar-scan.sh "$@" 2>&1 </dev/null)
    RC=$?
    CALLS=$(cat "$STUB/calls")
}
# check <case> <exit> <message>: what every case has to hold.
check() {
    assert_eq "$RC" "$2" "$1: exit $2"
    assert_has "$OUT" "$3" "$1: says so"
    assert_lacks "$OUT$CALLS" "$TOKEN" "$1: the token is in no output and on no command line"
    assert_lacks "$CALLS" UNMODELED "$1: no unexpected request"
    assert_eq "$(ls "$W/tmp"; ls -d "$W/$CACHE"/run.* 2>/dev/null)" "" "$1: leaves no temporary files"
}
SCANNED='scanner -D'
DELETED='--data-urlencode branch=trial-'
CACHE=home/.cache/irrlicht/sonar-scanner
CACHED="$CACHE/$ARCHIVE_NAME"

# ── A scan that works ────────────────────────────────────────────────────
new_world
run
check "publish" 0 "Open issues: 42"
assert_eq "$(cat "$STUB/scanned-commit")" "$(g -C "$W/origin.git" rev-parse main)" "publish: scans the fetched tip of origin/main"
assert_eq "$(cat "$STUB/scanned-files")" "$(printf 'only-on-origin\nsonar-project.properties\ntools')" "publish: scans a clean copy"
assert_has "$(cat "$STUB/scanned-in")" "/$CACHE/run." "publish: scans outside TMPDIR"
assert_eq "$(cat "$STUB/scanner-token")" "$TOKEN" "publish: the scanner gets the token through its environment"
assert_has "$(cat "$STUB/config")" "Authorization: Bearer $TOKEN" "publish: curl gets the token on stdin"
assert_has "$CALLS" "-Dsonar.host.url=https://sonarcloud.io -Dsonar.organization=org -Dsonar.projectKey=key -Dsonar.sources=." "publish: scanner arguments"
assert_lacks "$CALLS" "sonar.branch.name" "publish: names no branch, so the result is main's"
assert_lacks "$CALLS" project_branches "publish: deletes no Sonar branch"
rm "$STUB/archive"
run
check "second run" 0 "Open issues: 42"

new_world
run --trial
check "trial" 0 "trial succeeded"
assert_eq "$(cat "$STUB/scanned-commit")" "$(g -C "$W/tree" rev-parse HEAD)" "trial: scans HEAD"
assert_has "$CALLS" "-Dsonar.branch.name=trial-" "trial: scans under a throwaway branch"
assert_has "$CALLS" "$DELETED" "trial: deletes the Sonar branch"
assert_lacks "$CALLS" issues/search "trial: claims no findings"

# ── Refusals: nothing is scanned ─────────────────────────────────────────
for setting in SONAR_TOKEN SONAR_ORGANIZATION SONAR_PROJECT_KEY; do
    new_world
    grep -v "^$setting=" "$W/main/.env" >"$W/env" && mv "$W/env" "$W/main/.env"
    run
    check "no $setting" 2 "$setting is not set"
    assert_eq "$CALLS" "" "no $setting: nothing downloaded, nothing scanned"
done

new_world no-properties
run
check "origin/main without sonar-project.properties" 2 "has no sonar-project.properties"
assert_eq "$CALLS" "" "origin/main without sonar-project.properties: nothing scanned"

new_world
STUB_OS=Linux run
check "another platform" 2 "runs on macOS arm64 only"

new_world
run --publish
check "unknown option" 2 "usage:"
assert_eq "$CALLS" "" "unknown option: nothing scanned"

# ── The scanner archive ──────────────────────────────────────────────────
new_world
cp "$SCRIPT" "$W/tree/tools/sonar-scan.sh"
run
check "download with a wrong checksum" 1 "wrong checksum: https://binaries.sonarsource.com/"
assert_has "$OUT" "has $STUB_SUM, pinned is $PIN" "download with a wrong checksum: names both sums"
assert_lacks "$CALLS" "$SCANNED" "download with a wrong checksum: not run"
if [[ -e "$W/$CACHED" ]]; then fail "download with a wrong checksum: not kept"; else pass "download with a wrong checksum: not kept"; fi

new_world
mkdir -p "$W/$(dirname "$CACHED")"
echo tampered >"$W/$CACHED"
run
check "cached archive with a wrong checksum" 1 "wrong checksum: $W/home/"
assert_eq "$CALLS" "" "cached archive with a wrong checksum: not run"

new_world
rm "$STUB/archive"
run
check "failed download" 1 "could not download https://binaries.sonarsource.com/"

# ── The scan and the server-side task ────────────────────────────────────
# Each runs as a trial, which also has to delete its Sonar branch on the way out.
new_world
: >"$STUB/scanner-fails"
printf 404 >"$STUB/delete-status"
run --trial
check "failed scan" 1 "ended with exit 3"
assert_has "$OUT" "ERROR no analysis for you, token <token>" "failed scan: shows the scanner's error without the token"
assert_has "$OUT" "WARN  the stub is slow today" "failed scan: shows the scanner's warning"
assert_has "$OUT" "Caused by: java.net.ConnectException: stub refused <token>" "failed scan: shows the cause without the token"
assert_has "${OUT%%Caused by:*}" "ERROR no analysis" "failed scan: shows both in the scanner's order"
assert_has "${OUT%%Caused by:*}" "stub wrapper" "failed scan: shows the exception that ended it"
assert_lacks "${OUT%%Caused by:*}" "stub.Frame" "failed scan: shows them before the last lines"
assert_has "$OUT" "at stub.Frame40(Stub.java)" "failed scan: shows the last lines"
assert_has "$CALLS" "$DELETED" "failed scan: still asks for the deletion"
assert_has "$OUT" "there is no Sonar branch trial-" "failed scan: no branch is not an error of its own"

new_world
: >"$STUB/fails-after-upload"
printf 404 >"$STUB/delete-status"
run --trial
check "scan failed after its upload" 1 "ended with exit 4"
assert_has "$OUT" "named no error, no warning and no cause" "scan failed after its upload: says that the output explains nothing"
assert_has "$OUT" "may still create the Sonar branch trial-" "scan failed after its upload: names the branch that may appear"
assert_lacks "$OUT" "there is no Sonar branch" "scan failed after its upload: does not say there is none"

new_world
: >"$STUB/no-report"
run --trial
check "scan without a server task" 1 "unreadable answer: the scanner reported success but named no server task"
assert_has "$CALLS" "$DELETED" "scan without a server task: deletes the Sonar branch"

for state in FAILED CANCELED; do
    new_world
    echo "{\"task\":{\"status\":\"$state\",\"errorMessage\":\"stub reason\"}}" >"$STUB/task-2"
    run --trial
    check "server task $state" 1 "server task task-7 ended as $state: stub reason"
    assert_has "$CALLS" "$DELETED" "server task $state: deletes the Sonar branch"
done

new_world
rm "$STUB/task-2"
printf 404 >"$STUB/delete-status"
DEADLINE=0 run --trial
check "endless server task" 1 "server task task-7 is still PENDING after"
assert_has "$OUT" "may still create the Sonar branch trial-" "endless server task: names the branch that may appear"

# case <name> <answer> <message>
while IFS='|' read -r name answer message; do
    new_world
    printf '%s' "$answer" >"$STUB/task-1"
    run --trial
    check "task answer: $name" 1 "unreadable answer: $message"
    assert_has "$CALLS" "$DELETED" "task answer: $name: deletes the Sonar branch"
done <<'EOF'
server error|DOWN|could not read the state
not JSON|<html>sign in</html>|server task task-7 came back without a state
no state|{"task":{}}|server task task-7 came back without a state
unknown state|{"task":{"status":"MAYBE"}}|server task task-7 has the unknown state 'MAYBE'
EOF

while IFS='|' read -r name answer message; do
    new_world
    printf '%s' "$answer" >"$STUB/issues"
    run
    check "issue count: $name" 1 "unreadable answer: origin/main ($(g -C "$W/origin.git" rev-parse main | cut -c1-9)) is published, but $message"
done <<'EOF'
server error|DOWN|the number of open issues could not be read
not JSON|<html>sign in</html>|the issue search came back without a total
no total|{"issues":[]}|the issue search came back without a total
EOF

for status in 403 404; do
    new_world
    printf %s "$status" >"$STUB/delete-status"
    run --trial
    check "branch deletion answers $status" 1 "could not delete the Sonar branch trial-"
done

# ── The report script ────────────────────────────────────────────────────
new_world
cp "$REPORT_SCRIPT" "$W/main/tools/sonarqube-report.sh"
OUT=$(cd "$W/main" && env -i HOME="$W/home" PATH="$BIN:/usr/bin:/bin" STUB="$STUB" \
    /bin/bash tools/sonarqube-report.sh 2>&1 </dev/null)
RC=$?
CALLS=$(cat "$STUB/calls")
check "report" 0 '"total": 42'
assert_has "$CALLS" "https://sonarcloud.io/api/issues/search?organization=org&componentKeys=key" "report: asks for the project's issues"
assert_has "$(cat "$STUB/config")" "Authorization: Bearer $TOKEN" "report: curl gets the token on stdin"

if [[ $fails -gt 0 ]]; then
    printf '%s assertion(s) failed\n' "$fails"
    exit 1
fi
echo "sonar-scan_test: all cases passed"
