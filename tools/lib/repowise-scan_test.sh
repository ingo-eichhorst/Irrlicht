#!/usr/bin/env bash
# repowise-scan_test.sh — drives tools/repowise-scan.sh (#2364) against a stub
# uv, a stub sandbox-exec and a stub repowise, without network. Each way a run
# can end is a case here: it has to exit with the right status, say its own
# message, and leave no temporary directory. What protects the host is asserted
# one by one: the sandbox's rules, repowise's options and its environment.
#
# The stub sandbox-exec records the profile and runs the command unprotected, so
# nothing here shows that macOS enforces the rules.
#
# Every case runs a copy of the script in a throwaway clone with its own HOME,
# under `env -i` and with PATH set to a directory of stubs and links, so the real
# cache and the real settings are out of reach. The script runs under the bash
# that runs this test. A stub exits 64 on a call it does not model.
#
# REPOWISE_SCAN_TEST_SCRIPT=<path> tests that script instead of
# tools/repowise-scan.sh, for trying a mutation without touching the tree.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="${REPOWISE_SCAN_TEST_SCRIPT:-$REPO_ROOT/tools/repowise-scan.sh}"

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
# assert_line <text> <whole line> <name>
assert_line() { assert_has $'\n'"$1"$'\n' $'\n'"$2"$'\n' "$3"; }

[[ -f "$SCRIPT" ]] || { echo "FAIL: $SCRIPT is missing"; exit 1; }
WORK="$(mktemp -d)" || { echo "FAIL: mktemp failed"; exit 1; }
trap 'rm -rf "${WORK:?}"' EXIT

# ── Stubs ────────────────────────────────────────────────────────────────
BIN="$WORK/bin"
mkdir -p "$BIN"
for tool in awk cp cut dirname jq mkdir mktemp nice perl shasum tail; do
    ln -s "$(command -v "$tool")" "$BIN/$tool" ||
        { echo "FAIL: repowise-scan_test needs '$tool' on PATH"; exit 1; }
done

# git: the real one, but a call with the argument named in $STUB/git-fails fails.
REAL_GIT=$(command -v git) || { echo "FAIL: repowise-scan_test needs 'git' on PATH"; exit 1; }
cat >"$BIN/git" <<EOS
#!/bin/sh
for argument; do
  [ ! -f "\$STUB/git-fails" ] || [ "\$argument" != "\$(/bin/cat "\$STUB/git-fails")" ] || exit 1
done
exec "$REAL_GIT" "\$@"
EOS

cat >"$BIN/uname" <<'EOS'
#!/bin/sh
[ "$*" = -s ] || exit 64
echo "${STUB_OS:-Darwin}"
EOS

cat >"$BIN/rm" <<'EOS'
#!/bin/sh
[ ! -f "$STUB/rm-fails" ] || { echo 'rm: stub: no' >&2; exit 1; }
exec /bin/rm "$@"
EOS

# uv: `venv` makes the directory its last argument names, `pip install` puts the
# stub repowise into it. $STUB/install-fails stops halfway, with a repowise that
# is there already; $STUB/installs-nothing succeeds without one;
# $STUB/other-run-wins finishes another run's environment in the meantime.
cat >"$BIN/uv" <<'EOS'
#!/bin/sh
PATH=/usr/bin:/bin
printf 'uv %s\n' "$*" >>"$STUB/calls"
case "$1 $2" in
  venv\ *)
    for dir; do :; done
    mkdir -p "$dir/bin"
    : >"$dir/bin/python"
    chmod +x "$dir/bin/python"
    exit 0 ;;
  'pip install') ;;
  *) echo "UNMODELED uv $*" >>"$STUB/calls"; exit 64 ;;
esac
while [ $# -gt 0 ]; do
  case "$1" in
    --python) dir=$2; shift ;;
    --requirements) requirements=$2; shift ;;
  esac
  shift
done
cp "$requirements" "$STUB/installed-from"
[ -f "$STUB/installs-nothing" ] ||
  sed "s|@STUB@|$STUB|" "$STUB/../../repowise" >"$dir/bin/repowise"
chmod +x "$dir/bin/"*
[ ! -f "$STUB/install-fails" ] || { echo 'stub: hash mismatch for left-pad' >&2; exit 1; }
if [ -f "$STUB/other-run-wins" ]; then
  other="$dir/../../env-$(shasum -a 256 "$requirements" | cut -d' ' -f1)"
  cp -R "$dir" "$other"
  : >"$other/winner"
fi
EOS

# sandbox-exec: records the profile and its parameter and runs the command.
# $STUB/in-sandbox exists while it runs.
cat >"$BIN/sandbox-exec" <<'EOS'
#!/bin/sh
PATH=/usr/bin:/bin
[ "$1 $3" = '-p -D' ] || { echo "UNMODELED sandbox-exec $*" >>"$STUB/calls"; exit 64; }
echo sandbox-exec >>"$STUB/calls"
printf '%s\n' "$2" >"$STUB/profile"
printf '%s\n' "$4" >"$STUB/parameter"
shift 4
: >"$STUB/in-sandbox"
"$@"
status=$?
rm "${STUB:?}/in-sandbox"
exit $status
EOS

# repowise: records how it was called. It gets a cleared environment, so the stub
# uv writes the world's directory into it. $STUB/init-fails and
# $STUB/health-fails make a command fail, $STUB/init-hangs makes it wait for a
# signal (at most a minute). $STUB/health is the answer.
cat >"$WORK/repowise" <<'EOS'
#!/bin/sh
STUB='@STUB@'
[ -f "$STUB/in-sandbox" ] || echo "UNPROTECTED repowise $*" >>"$STUB/calls"
echo "repowise $1" >>"$STUB/calls"
printf '%s\n' "$@" >"$STUB/$1-args"
env >"$STUB/$1-env"
pwd >"$STUB/$1-in"
if [ -f "$STUB/$1-fails" ]; then
  i=0
  while [ $((i += 1)) -le 40 ]; do echo "stub $1 line $i."; done >&2
  exit 3
fi
case "$1" in
  init)
    git rev-parse HEAD >"$STUB/scanned-commit"
    ls >"$STUB/scanned-files"
    find .git/objects -type f -links +1 >"$STUB/hard-links"
    if [ -f "$STUB/init-hangs" ]; then
      i=0
      while [ $((i += 1)) -le 60 ]; do : >"$STUB/init-started"; sleep 1; done
    fi ;;
  health)
    echo 'stub health note' >&2
    cat "$STUB/health" ;;
  *) echo "UNMODELED repowise $*" >>"$STUB/calls"; exit 64 ;;
esac
EOS
chmod +x "$BIN/uname" "$BIN/git" "$BIN/rm" "$BIN/uv" "$BIN/sandbox-exec"

# Twelve files, not in order, two of them with the same score.
GOOD='{"kpis":{"average_health":8.63,"hotspot_health":5.71,"file_count":12},"metrics":[
 {"file_path":"k.go","score":9.5,"nloc":11},{"file_path":"b.js","score":1.91,"nloc":2013},
 {"file_path":"a.js","score":1.08,"nloc":1874},{"file_path":"c d.swift","score":2.31,"nloc":658},
 {"file_path":"c.swift","score":2.31,"nloc":900},{"file_path":"e.go","score":3.5,"nloc":5},
 {"file_path":"f.go","score":4.5,"nloc":6},{"file_path":"g.go","score":5.5,"nloc":7},
 {"file_path":"h.go","score":6.5,"nloc":8},{"file_path":"i.go","score":7.5,"nloc":9},
 {"file_path":"j.go","score":8.5,"nloc":0},{"file_path":"l.go","score":9.75,"nloc":12}]}'

# ── Worlds ───────────────────────────────────────────────────────────────
g() { git -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }

# new_world: a fresh origin, a main checkout and a linked worktree that runs the
# script. The worktree is one commit ahead of origin/main and has an uncommitted
# file, so scanning the wrong thing shows. HOME is a symlink, because the sandbox
# needs real paths.
new_world() {
    W="$WORK/world-$((++worlds))"
    STUB="$W/stub"
    mkdir -p "$STUB" "$W/real-home" "$W/tmp"
    ln -s "$W/real-home" "$W/home"
    {
        g init -q -b main "$W/seed"
        mkdir "$W/seed/tools"
        cp "$SCRIPT" "$W/seed/tools/repowise-scan.sh"
        echo 'repowise==0.66.0 --hash=sha256:stub' >"$W/seed/tools/repowise-requirements.txt"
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
    TIP=$(g -C "$W/origin.git" rev-parse main)
    CACHE="$(cd "$W/real-home" && pwd -P)/.cache/irrlicht/repowise"
    LOCK="$W/tree/tools/repowise-requirements.txt"
    printf '%s' "$GOOD" >"$STUB/health"
}
worlds=0

# start [argument...]: runs the script in the worktree. LEAK stands for anything
# in the caller's environment. A shell cannot trap a signal that was ignored when
# it started, and a job started with `&` gets SIGINT ignored, so perl puts INT and
# PIPE back first: the cases below then hold however this test was started.
start() {
    # shellcheck disable=SC2016  # perl's variables, not the shell's
    cd "$W/tree" && exec perl -e '$SIG{$_} = "DEFAULT" for qw(INT PIPE); exec @ARGV or die' env -i HOME="$W/home" TMPDIR="$W/tmp" PATH="${USE_BIN:-$BIN}" LEAK=leak \
        STUB="$STUB" STUB_OS="${STUB_OS:-Darwin}" "$BASH" tools/repowise-scan.sh "$@" 2>&1 </dev/null
}
# run [argument...]: sets OUT, RC and CALLS.
run() {
    : >"$STUB/calls"
    OUT=$(start "$@")
    RC=$?
    CALLS=$(cat "$STUB/calls")
}
leftovers() { ls "$W/tmp"; ls -d "$CACHE"/run.* 2>/dev/null; }
# check <case> <exit> <message>: what every case has to hold.
check() {
    assert_eq "$RC" "$2" "$1: exit $2"
    assert_has "$OUT" "$3" "$1: says so"
    assert_lacks "$CALLS" UNMODELED "$1: no unexpected call"
    assert_lacks "$CALLS" UNPROTECTED "$1: repowise runs only in the sandbox"
    assert_eq "$(leftovers)" "" "$1: leaves no temporary files"
}
SCORED="of 10 for production code ("

# ── Refusals: nothing is started and nothing is written ──────────────────
refused() {
    check "$1" 2 "$2"
    assert_eq "$CALLS$(ls -A "$W/real-home")" "" "$1: starts nothing, writes nothing"
}
new_world
for arguments in '--publish' '--top' '--top 0' '--top 03' '--top -1' '--top x' '--top 3 4' '3'; do
    # shellcheck disable=SC2086  # the arguments are meant to split
    run $arguments
    refused "arguments '$arguments'" "usage: tools/repowise-scan.sh [--top N]"
done
STUB_OS=Linux run
refused "another platform" "the sandbox needs macOS, this is Linux"
for missing in git jq perl sandbox-exec shasum uv; do
    mkdir "$WORK/without-$missing"
    for tool in "$BIN"/*; do
        [[ "$tool" == "$BIN/$missing" ]] || ln -s "$tool" "$WORK/without-$missing/"
    done
    USE_BIN="$WORK/without-$missing" run
    refused "no $missing" "'$missing' is not on PATH"
done
mv "$LOCK" "$W/lock"
run
refused "no lock file" "tools/repowise-requirements.txt is missing"
mv "$W/lock" "$LOCK"
echo 'refs/remotes/origin/main^{commit}' >"$STUB/git-fails"
run
refused "no commit on origin/main" "origin/main names no commit"
mv "$STUB/git-fails" "$STUB/git-works"
g -C "$W/origin.git" branch -m main trunk
run
refused "no main on origin" "could not fetch origin/main"
mv "$W/tree/.git" "$W/dot-git"
run
refused "not a checkout" "is not a git checkout"

# ── A scan that works ────────────────────────────────────────────────────
new_world
run
check "scan" 0 "$SCORED"
EXPECTED="repowise-scan: installing repowise, once for this lock file
repowise-scan: scanning origin/main (${TIP:0:9})
repowise-scan: scanned origin/main (${TIP:0:9})
repowise-scan: score 8.63 of 10 for production code (12 files)
repowise-scan: hotspot score 5.71 of 10, for the files that change most
repowise-scan: weakest files (score, lines of code, path):
   1.08    1874  a.js
   1.91    2013  b.js
   2.31     900  c.swift
   2.31     658  c d.swift
    3.5       5  e.go
    4.5       6  f.go
    5.5       7  g.go
    6.5       8  h.go
    7.5       9  i.go
    8.5       0  j.go
repowise-scan: the score is a hint where to look first, not a target to reach"
assert_eq "$OUT" "$EXPECTED" "scan: prints the commit, both scores, ten files and the hint"
assert_eq "$(cat "$STUB/scanned-commit")" "$TIP" "scan: scans the fetched tip of origin/main"
assert_eq "$(cat "$STUB/scanned-files")" "$(printf 'only-on-origin\ntools')" "scan: scans a clean copy"
assert_eq "$(cat "$STUB/hard-links")" "" "scan: the copy shares no file with the checkout"

# The sandbox
assert_eq "$(cat "$STUB/profile")" '(version 1)
(allow default)
(deny network*)
(deny file-write*)
(allow file-write* (subpath (param "RUN_DIR")) (subpath "/dev"))' "scan: sandbox without network, writes only to the run's directory and /dev"
RUN_DIR=$(cat "$STUB/parameter")
RUN_DIR=${RUN_DIR#RUN_DIR=}
assert_eq "${RUN_DIR%.*}" "$CACHE/run" "scan: the sandbox gets the real path of the run's directory"
assert_eq "$(grep -v '^uv ' "$STUB/calls")" "sandbox-exec
repowise init
sandbox-exec
repowise health" "scan: both repowise commands go through the sandbox"

# The options of `repowise init`. Each one here keeps it from changing something
# outside .repowise/, from asking, or from calling a model.
ARGS=$(cat "$STUB/init-args")
for option in --yes --no-workspace --no-prose --no-onboarding --no-editor-setup --no-hook \
    --no-distill-hook --no-codex --no-claude-md --no-agents --no-save-key; do
    assert_line "$ARGS" "$option" "scan: init gets $option"
done
assert_line "$ARGS" $'--exclude\nreplaydata/' "scan: init leaves replaydata/ out"
assert_line "$ARGS" $'--mode\nstandard' "scan: init runs in standard mode"
assert_line "$ARGS" $'--max-file-pages\n1' "scan: init writes as few pages as possible"
assert_eq "$(cat "$STUB/health-args")" $'health\n--scope\nproduction\n--format\njson' "scan: health counts production code only"

# The environment of both commands
for command in init health; do
    assert_eq "$(cat "$STUB/$command-in")" "$RUN_DIR/source" "scan: $command runs in the copy"
    ENVIRONMENT=$(cat "$STUB/$command-env")
    for setting in "HOME=$RUN_DIR/home" "TMPDIR=$RUN_DIR/tmp" "XDG_CONFIG_HOME=$RUN_DIR/home/.config" \
        "XDG_CACHE_HOME=$RUN_DIR/home/.cache" "XDG_DATA_HOME=$RUN_DIR/home/.local/share" \
        "XDG_STATE_HOME=$RUN_DIR/home/.local/state" DO_NOT_TRACK=1 REPOWISE_TELEMETRY_DISABLED=1 \
        REPOWISE_OFFLINE=1 REPOWISE_SKIP_EDITOR_SETUP=1 REPOWISE_NO_SAVE_KEY=1; do
        assert_line "$ENVIRONMENT" "$setting" "scan: $command gets ${setting%%=*}"
    done
    assert_lacks "$ENVIRONMENT" LEAK "scan: $command gets nothing of the caller's environment"
done

# ── The installed environment ────────────────────────────────────────────
lock_sum() { shasum -a 256 "$LOCK" | cut -d' ' -f1; }
# Without --relocatable, bin/repowise names the Python of the deleted run directory
# once the environment has moved, and every later run fails.
assert_has "$CALLS" "uv venv --no-config --no-python-downloads --python 3.13 --relocatable $RUN_DIR/" "install: makes an environment that can be moved, with a Python of this host"
assert_has "$CALLS" "uv pip install --no-config " "install: ignores the host's uv settings"
assert_has "$CALLS" " --require-hashes --only-binary :all: " "install: checks every hash and builds nothing"
assert_has "$CALLS" " --cache-dir $RUN_DIR/" "install: leaves uv's own cache alone"
assert_eq "$(cat "$STUB/installed-from")" "$(cat "$LOCK")" "install: installs from the lock file"
FIRST_ENV="env-$(lock_sum)"
assert_eq "$(ls "$CACHE")" "$FIRST_ENV" "install: keeps the environment under the lock file's checksum"

run --top 3
check "second run" 0 "$SCORED"
assert_eq "$OUT" "$(printf '%s\n' "$EXPECTED" | sed -e 1d -e '/^ *[3-8]\.5 /d' -e '/c d.swift/d')" "second run: --top 3 prints three files"
assert_lacks "$CALLS" "uv " "second run: reuses the environment"

echo '# changed' >>"$LOCK"
run
check "changed lock file" 0 "$SCORED"
assert_has "$CALLS" "uv pip install" "changed lock file: installs again"
assert_eq "$(ls "$CACHE")" "$(printf '%s\n' "$FIRST_ENV" "env-$(lock_sum)" | sort)" "changed lock file: gets an environment of its own"

mv "$CACHE/env-$(lock_sum)/bin/python" "$W/python"
run
check "environment without its Python" 1 "env-$(lock_sum) has lost its Python: delete that directory"
assert_lacks "$CALLS" repowise "environment without its Python: not used"

new_world
: >"$STUB/install-fails"
run
check "failed install" 1 "could not install repowise"
assert_has "$OUT" "stub: hash mismatch for left-pad" "failed install: shows uv's output"
assert_lacks "$CALLS" sandbox-exec "failed install: scans nothing"
assert_eq "$(ls "$CACHE")" "" "failed install: keeps nothing"
mv "$STUB/install-fails" "$STUB/install-works"
run
check "run after a failed install" 0 "$SCORED"
assert_has "$CALLS" "uv pip install" "run after a failed install: installs again"

new_world
: >"$STUB/installs-nothing"
run
check "install without repowise" 1 "installs no bin/repowise"
assert_eq "$(ls "$CACHE")" "" "install without repowise: keeps nothing"

new_world
: >"$STUB/other-run-wins"
run
check "another run installs faster" 0 "$SCORED"
assert_eq "$(ls "$CACHE"/env-*)" $'bin\nwinner' "another run installs faster: its environment is used as it is"

new_world
mkdir "$W/no-rename"
for tool in "$BIN"/*; do [[ "$tool" == "$BIN/perl" ]] || ln -s "$tool" "$W/no-rename/"; done
printf '#!/bin/sh\nexit 1\n' >"$W/no-rename/perl"
chmod +x "$W/no-rename/perl"
USE_BIN="$W/no-rename" run
check "environment that cannot be moved" 1 "could not move the environment to $CACHE/env-$(lock_sum)"
assert_lacks "$CALLS" sandbox-exec "environment that cannot be moved: scans nothing"

# ── Failures on the way ──────────────────────────────────────────────────
new_world
echo 'a file' >"$W/real-home/.cache"
run
check "no room for the cache" 1 "could not make $W/home/.cache/irrlicht/repowise"
mv "$W/real-home/.cache" "$W/not-a-cache"
mkdir -p "$CACHE"
chmod 500 "$CACHE"
run
check "read-only cache" 1 "could not make a temporary directory"
chmod 700 "$CACHE"

for step in "clone|could not clone the repository" "checkout|could not check out origin/main (${TIP:0:9})"; do
    echo "${step%|*}" >"$STUB/git-fails"
    run
    check "failed ${step%|*}" 1 "${step#*|}"
    assert_lacks "$CALLS" sandbox-exec "failed ${step%|*}: scans nothing"
done
mv "$STUB/git-fails" "$STUB/git-works"

for command in init health; do
    : >"$STUB/$command-fails"
    run
    check "failed $command" 1 "repowise $command ended with exit 3"
    assert_has "$OUT" "stub $command line 40." "failed $command: shows the last lines"
    assert_lacks "$OUT" "stub $command line 1." "failed $command: shows only the last lines"
    assert_lacks "$OUT" "$SCORED" "failed $command: prints no score"
    mv "$STUB/$command-fails" "$STUB/$command-works"
done

# bad_answer <name> <message>: a run on the answer that is in $STUB/health.
bad_answer() {
    run
    check "answer with $1" 1 "unreadable answer: repowise health gave $2"
    assert_lacks "$OUT" "$SCORED" "answer with $1: prints no score"
    assert_has "$OUT" "stub health note" "answer with $1: shows the last lines"
}
# Each line: <name>|<jq filter that breaks the good answer>|<message>
while IFS='|' read -r name filter message; do
    jq "$filter" <<<"$GOOD" >"$STUB/health" || fail "answer with $name: the filter works"
    bad_answer "$name" "$message"
done <<'EOS'
no output|empty|nothing
a list|[.]|no readable JSON
no numbers|{}|no score for production code
no production score|del(.kpis.average_health)|no score for production code
a production score in words|.kpis.average_health = "8.63"|no score for production code
a production score of zero|.kpis.average_health = 0|no score for production code
a production score of 86|.kpis.average_health = 86|no score for production code
no hotspot score|.kpis.hotspot_health = null|no hotspot score
a hotspot score of zero|.kpis.hotspot_health = 0|no hotspot score
no file count|del(.kpis.file_count)|no scored files
zero files|.kpis.file_count = 0|no scored files
no list of files|del(.metrics)|no scored files
an empty list of files|.metrics = []|no scored files
a file without a score|del(.metrics[4].score)|a file without path, score or lines
a file without lines|.metrics[4].nloc = null|a file without path, score or lines
a file without a path|.metrics[4].file_path = ""|a file without path, score or lines
EOS
# jq cannot write these two.
echo 'Traceback (most recent call last):' >"$STUB/health"
bad_answer "text" "no readable JSON"
sed 's/8\.63/NaN/' <<<"$GOOD" >"$STUB/health"
bad_answer "NaN for a score" "no score for production code"
printf '%s' "$GOOD" >"$STUB/health"

# ── Interrupts ───────────────────────────────────────────────────────────
# As from a terminal, the signal goes to the whole process group: `set -m` gives
# the run one of its own.
: >"$STUB/init-hangs"
for signal in INT:130 TERM:143; do
    name="SIG${signal%:*}"
    rm -f "${STUB:?}/init-started"
    : >"$STUB/calls"
    set -m
    start >"$W/out" &
    group=$!
    set +m
    waited=0
    until [[ -f "$STUB/init-started" || $waited -ge 300 ]]; do
        sleep 0.1
        waited=$((waited + 1))
    done
    [[ -f "$STUB/init-started" ]] || fail "$name: the scan started" "not within $waited waits of 0.1 s"
    assert_has "$(leftovers)" "$CACHE/run." "$name: the temporary directory was there"
    kill "-${signal%:*}" -- "-$group"
    wait "$group" 2>/dev/null
    RC=$?
    OUT=$(cat "$W/out")
    CALLS=$(cat "$STUB/calls")
    check "$name" "${signal#*:}" "scanning origin/main"
    assert_lacks "$OUT" "$SCORED" "$name: prints no score"
done
mv "$STUB/init-hangs" "$STUB/init-returns"

# A reader that is gone, as in `repowise-scan.sh 2>&1 | head -1`. Descriptor 4 is a
# pipe nobody reads. Only a newer bash goes red here without the script's PIPE
# trap, or with a plain `exit 141` in it: seen with 5.3.20, not with 3.2.57.
mkfifo "$W/pipe"
exec 3<>"$W/pipe" 4>"$W/pipe" 3>&-
: >"$STUB/calls"
(start >&4)
RC=$?
exec 4>&-
if [[ $RC -ne 0 ]]; then pass "closed pipe: is a failure"; else fail "closed pipe: is a failure" "exit 0"; fi
assert_eq "$(ls -d "$CACHE")" "$CACHE" "closed pipe: the run got as far as its temporary directory"
assert_eq "$(leftovers)" "" "closed pipe: leaves no temporary files"

# The last case, because its temporary directory stays.
: >"$STUB/rm-fails"
run
assert_eq "$RC" 1 "failed clean-up: exit 1"
assert_has "$OUT" "could not remove $CACHE/run." "failed clean-up: names the directory"

if [[ $fails -gt 0 ]]; then
    printf '%s assertion(s) failed\n' "$fails"
    exit 1
fi
echo "repowise-scan_test: all cases passed"
