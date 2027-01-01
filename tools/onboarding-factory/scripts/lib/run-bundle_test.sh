#!/usr/bin/env bash
# run-bundle_test.sh — unit tests for lib/run-bundle.sh (#2223).
#
# run-cell-bundle_test.sh proves the bundle lands through each real runner; this
# file pins the lib's own contracts, each of which a whole-rig run could pass
# by accident:
#   - prune removes an expired bundle and only that (exact bundle_dir, NUL-safe
#     names, inside the root, through a symlinked root), and says so loudly
#     when it cannot look;
#   - the handler runs the registered teardowns (last first), then the daemon's,
#     then copies, and a failing teardown never skips the copy;
#   - a dead stdout pipe never reaches the manifest, ends the run at that write
#     through the handler, and leaves children's SIGPIPE alone (section `pipe`);
#   - a TERMed run exits 143 and exit_code says what the handler returned
#     (section `signal`);
#   - failed_at names a line only when it can check it (sections `handler`,
#     `locate`, `probe`);
#   - spawn-record-daemon.sh's disarm leaves the handler armed (the hand-over);
#   - the copy leaves out exactly the agent homes, the config backup and the
#     mock binary, and lists them;
#   - a missing or unparseable manifest becomes an ERROR verdict;
#   - the end version is re-read, and nothing runs when precheck measured none.
# RUN_BUNDLE_TEST_ONLY=<section> runs one section (the mutation rows use it).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
LIB="$DIR/run-bundle.sh"
SRD="$DIR/spawn-record-daemon.sh"
command -v jq >/dev/null || { echo "run-bundle_test: jq is required" >&2; exit 2; }
# The subjects run under the `bash` on PATH, which is what a maintainer's Mac with
# Homebrew first on PATH runs (5.x) — or /bin/bash 3.2. Say which, so a log
# shows what it proves.
echo "run-bundle_test: subjects run under bash $(bash -c 'printf %s "$BASH_VERSION"') ($(command -v bash))"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

ONLY="${RUN_BUNDLE_TEST_ONLY:-}"
fails=0
ran=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() { [[ "$2" == "$3" ]] && pass "$1" || fail "$1" "$2" "$3"; return 0; }
assert_contains() { [[ "$3" == *"$2"* ]] && pass "$1" || fail "$1" "*$2*" "$3"; return 0; }
present() { [[ -e "$1" ]] && echo present || echo absent; }
want() { [[ -z "$ONLY" || "$ONLY" == "$1" ]] && { ran=$((ran + 1)); return 0; }; return 1; }

# run_script <name> <body> — run <body> in a fresh bash that has sourced the
# lib(s) under `set -euo pipefail`, the way the runners do. Output in
# $TMP/<name>.out, status in SCRIPT_RC.
# RUN_SCRIPT_SIGPIPE=DEFAULT|IGNORE starts the script with that SIGPIPE
# disposition instead of the caller's: a disposition ignored when bash starts
# cannot be trapped or reset from inside it, and GitHub's macOS runner starts
# steps with SIGPIPE ignored (go-test job 154060434001 printed
# child-sigpipe=IGNORE for an unpinned run).
# LC_ALL=C because Homebrew's bash translates the message the `set -u` case
# reads.
run_script() {
  local name="$1" body="$2" pre=()
  [[ -z "${RUN_SCRIPT_SIGPIPE:-}" ]] || pre=(perl -e '$SIG{PIPE} = shift; exec @ARGV' "$RUN_SCRIPT_SIGPIPE")
  {
    printf 'set -euo pipefail\n'
    printf 'source %q\n' "$SRD"
    printf 'source %q\n' "$LIB"
    printf '%s\n' "$body"
  } > "$TMP/$name.sh"
  env LC_ALL=C HOME="$TMP/home" HERDR_SESSION=qa-none IRRLICHT_ONBOARD_RUNS_DIR="$TMP/$name-runs" \
    PATH="$TMP/bin:$PATH" ${pre[@]+"${pre[@]}"} bash "$TMP/$name.sh" > "$TMP/$name.out" 2>&1
  SCRIPT_RC=$?
}
mkdir -p "$TMP/home" "$TMP/bin"

# stamped <dir> — a run-manifest.json the way run_bundle_finalize stamps it
# (bundle_dir = the bundle's own path), which is what prune requires.
stamped() { jq -nc --arg d "$1" '{verdict: "ERROR", run_id: "x", bundle_dir: $d}' > "$1/run-manifest.json"; }

# --- prune ---------------------------------------------------------------------
if want prune; then
  echo "== prune removes an expired bundle and only that =="
  root="$TMP/prune-root"
  mkdir -p "$root/claudecode/old-run" "$root/claudecode/old-not-a-bundle" "$root/claudecode/fresh-run" \
    "$root/claudecode/old-run-deeper/nested" "$root/claudecode/old-staging-copy" "$root/claudecode/old-elsewhere"
  stamped "$root/claudecode/old-run"
  stamped "$root/claudecode/fresh-run"
  stamped "$root/claudecode/old-run-deeper/nested"
  # The review's case (#2223 F4): a staging dir copied in by hand carries the
  # same file name but no bundle_dir; one stamped for a different dir is not
  # this one either.
  echo '{"verdict": "STAGED", "staging": "/x/.build/refresh/claudecode/c-1"}' > "$root/claudecode/old-staging-copy/run-manifest.json"
  jq -nc '{bundle_dir: "/somewhere/else/other-run"}' > "$root/claudecode/old-elsewhere/run-manifest.json"
  # 2020-01-01: far past any KEEP_DAYS default, and `touch -t` is the spelling
  # both BSD and GNU touch accept.
  touch -t 202001010000 "$root/claudecode/old-run" "$root/claudecode/old-not-a-bundle" \
    "$root/claudecode/old-run-deeper/nested" "$root/claudecode/old-staging-copy" "$root/claudecode/old-elsewhere"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "prune reports success" "rc=0" "$out"
  assert_eq "the expired bundle is GONE" "absent" "$(present "$root/claudecode/old-run")"
  assert_eq "an expired dir with no run-manifest.json is kept (not ours)" "present" "$(present "$root/claudecode/old-not-a-bundle")"
  assert_eq "an expired staging copy (a run-manifest.json, no bundle_dir) is kept" "present" "$(present "$root/claudecode/old-staging-copy")"
  assert_eq "an expired dir whose bundle_dir names another dir is kept" "present" "$(present "$root/claudecode/old-elsewhere")"
  assert_eq "a fresh bundle is kept" "present" "$(present "$root/claudecode/fresh-run")"
  assert_eq "nothing deeper than <root>/<x>/<run> is touched" "present" "$(present "$root/claudecode/old-run-deeper/nested")"
  assert_contains "the removal is reported" "pruned 1 bundle" "$out"

  echo "== a KEEP_DAYS that is not a whole number prunes NOTHING, loudly =="
  mkdir -p "$root/x/old2"; stamped "$root/x/old2"; touch -t 202001010000 "$root/x/old2"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; IRRLICHT_ONBOARD_RUNS_KEEP_DAYS=" 30days" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "the refusal names the value" "is not a whole number" "$out"
  assert_contains "the refusal is a non-zero return" "rc=1" "$out"
  assert_eq "nothing was removed" "present" "$(present "$root/x/old2")"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; IRRLICHT_ONBOARD_RUNS_KEEP_DAYS="" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "an EMPTY KEEP_DAYS is refused too" "is not a whole number" "$out"

  echo "== prune never removes the current run's bundle, however old it reads =="
  mkdir -p "$root/y/current"; stamped "$root/y/current"; touch -t 202001010000 "$root/y/current"
  # RUN_BUNDLE_DIR is read by run_bundle_prune, which this subshell sources.
  # shellcheck source=run-bundle.sh disable=SC2034
  out="$( (source "$LIB"; RUN_BUNDLE_DIR="$root/y/current"; run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "prune reports success" "rc=0" "$out"
  assert_eq "the current run's bundle is kept" "present" "$(present "$root/y/current")"

  echo "== a find that fails is 'could not look', never 'nothing to prune' =="
  mkdir -p "$TMP/badfind"
  printf '#!/bin/sh\necho "find: simulated failure" >&2\nexit 1\n' > "$TMP/badfind/find"
  chmod +x "$TMP/badfind/find"
  # Its own expired bundle: the cases above legitimately pruned theirs.
  mkdir -p "$root/z/old3"; stamped "$root/z/old3"; touch -t 202001010000 "$root/z/old3"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; PATH="$TMP/badfind:$PATH" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "the failure is reported with find's own words" "could not look under $root (find exit 1: find: simulated failure)" "$out"
  assert_contains "and returns non-zero" "rc=1" "$out"
  assert_eq "the expired bundle is still there (nothing was guessed)" "present" "$(present "$root/z/old3")"

  echo "== prune keeps a staging dir of the current shape (review of PR #2242, finding 4) =="
  # finalize stamps bundle_dir into the STAGING manifest too, and a bundle's
  # subpath mirrors its staging dir's name, so a staging dir copied under a root
  # ends in the very <x>/<run> its bundle_dir names. Only a bundle_dir equal to
  # the dir's own path is this lib's.
  cur="$TMP/prune-cur"; mkdir -p "$cur/claudecode/c-1"
  jq -nc '{verdict: "STAGED", bundle_dir: "/somewhere/runs/claudecode/c-1", staging: "/x/.build/refresh/claudecode/c-1"}' \
    > "$cur/claudecode/c-1/run-manifest.json"
  touch -t 202001010000 "$cur/claudecode/c-1"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; run_bundle_prune "$cur"; echo "rc=$?") 2>&1)"
  assert_eq "a current-shape staging copy is kept" "present" "$(present "$cur/claudecode/c-1")"

  echo "== a name with a newline in it removes nothing else (finding 5) =="
  # find's output used to be split on newlines: an expired dir named
  # $'fresh\nzzz' read as the fresh sibling 'fresh', and $'x\nvictim' as
  # ./victim relative to the CWD, outside the root.
  nl="$TMP/prune-nl"; mkdir -p "$nl/a/fresh" "$nl/a/"$'fresh\nzzz' "$nl/a/"$'x\nvictim' "$TMP/prune-cwd/victim"
  stamped "$nl/a/fresh"
  jq -nc '{bundle_dir: "/anything/victim/victim"}' > "$TMP/prune-cwd/victim/run-manifest.json"
  touch -t 202001010000 "$nl/a/"$'fresh\nzzz' "$nl/a/"$'x\nvictim'
  # shellcheck source=run-bundle.sh
  out="$( (cd "$TMP/prune-cwd" && source "$LIB" && run_bundle_prune "$nl"; echo "rc=$?") 2>&1)"
  assert_contains "prune reports success" "rc=0" "$out"
  assert_eq "the fresh sibling 'fresh' is kept" "present" "$(present "$nl/a/fresh")"
  assert_eq "a dir in the CWD named by a newline's second line is kept" "present" "$(present "$TMP/prune-cwd/victim")"

  echo "== prune removes nothing find hands back from outside the root (finding 5) =="
  pf="$TMP/prune-pf"; mkdir -p "$pf/a" "$TMP/prune-out/a/run" "$TMP/outfind"
  stamped "$TMP/prune-out/a/run"
  touch -t 202001010000 "$TMP/prune-out/a/run"
  # A find that names one candidate outside the root, NUL- or newline-terminated
  # to match whichever way prune reads it.
  printf '#!/bin/sh\ncase " $* " in *" -print0 "*) printf "%%s\\0" %q ;; *) printf "%%s\\n" %q ;; esac\n' \
    "$TMP/prune-out/a/run" "$TMP/prune-out/a/run" > "$TMP/outfind/find"
  chmod +x "$TMP/outfind/find"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; PATH="$TMP/outfind:$PATH" run_bundle_prune "$pf"; echo "rc=$?") 2>&1)"
  assert_eq "a candidate outside the root is kept" "present" "$(present "$TMP/prune-out/a/run")"

  echo "== a symlinked root is descended, and its expired bundles go (finding 6) =="
  # BSD find (-P) does not descend a root that is itself a symlink, so prune
  # used to find nothing there and return 0. The bundle is stamped through the
  # link, as run_bundle_arm stamps it when IRRLICHT_ONBOARD_RUNS_DIR names one.
  real="$TMP/prune-real"; link="$TMP/prune-link"; mkdir -p "$real/a/old"; ln -s "$real" "$link"
  stamped "$link/a/old"
  touch -t 202001010000 "$real/a/old"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; run_bundle_prune "$link"; echo "rc=$?") 2>&1)"
  assert_contains "prune reports success" "rc=0" "$out"
  assert_eq "the expired bundle under a symlinked root is GONE" "absent" "$(present "$real/a/old")"

  echo "== a root given with a trailing slash still matches the stamped bundle_dir =="
  ts="$TMP/prune-ts"; mkdir -p "$ts/a/old"; stamped "$ts/a/old"; touch -t 202001010000 "$ts/a/old"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; run_bundle_prune "$ts/"; echo "rc=$?") 2>&1)"
  assert_eq "a root given as root/ still prunes its expired bundle" "absent" "$(present "$ts/a/old")"
fi

# --- handler order ---------------------------------------------------------------
if want handler; then
  echo "== the handler: registered teardowns (last first), then the daemon's, then the copy =="
  st="$TMP/h1-staging"; mkdir -p "$st"
  run_script h1 "
    mock_down() { echo mock >> '$TMP/h1.order'; }
    later_down() { echo later >> '$TMP/h1.order'; }
    stop_record_daemon() { echo daemon >> '$TMP/h1.order'; echo sigint > '$st/daemon.shutdown'; RECORD_DAEMON_TRAP_ARMED=0; return 0; }
    run_bundle_arm '$st' 'ad/cell-1'
    run_bundle_add_teardown mock_down
    run_bundle_add_teardown later_down
    RECORD_DAEMON_TRAP_ARMED=1
    exit 3"
  b="$TMP/h1-runs/ad/cell-1"
  assert_eq "the run's own status is kept" "3" "$SCRIPT_RC"
  assert_eq "teardown order" "later mock daemon" "$(tr '\n' ' ' < "$TMP/h1.order" 2>/dev/null | sed 's/ $//')"
  assert_eq "the daemon's last word reached the bundle (copied AFTER the stop)" "sigint" "$(cat "$b/daemon.shutdown" 2>/dev/null)"
  assert_eq "a run with no verdict gets ERROR" "ERROR" "$(jq -r .verdict "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "failed_at is the line that exited" "exit 3" "$(jq -r .failed_at.text "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "…and says the line is exact (an explicit exit)" "exit" "$(jq -r .failed_at.line_kind "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "exit_code is the run's" "3" "$(jq -r .exit_code "$b/run-manifest.json" 2>/dev/null)"

  echo "== a teardown cannot be registered with no handler to run it =="
  run_script h10 "
    mock_down() { :; }
    trap 'echo someone-else' EXIT
    run_bundle_add_teardown mock_down || { echo \"refused-rc=\$?\"; trap - EXIT; exit 0; }
    echo registered"
  assert_contains "it is refused" "refused-rc=1" "$(cat "$TMP/h10.out")"
  assert_contains "…naming the trap it found" "someone-else" "$(cat "$TMP/h10.out")"

  echo "== a failing teardown never skips the copy =="
  st="$TMP/h2-staging"; mkdir -p "$st"
  run_script h2 "
    stop_record_daemon() { RECORD_DAEMON_TRAP_ARMED=0; return 1; }
    run_bundle_arm '$st' 'ad/cell-2'
    RECORD_DAEMON_TRAP_ARMED=1
    exit 4"
  assert_eq "status is still the run's" "4" "$SCRIPT_RC"
  assert_eq "the bundle still landed" "present" "$(present "$TMP/h2-runs/ad/cell-2/run-manifest.json")"

  echo "== a teardown that fails on a CLEAN exit does not read as success =="
  st="$TMP/h3-staging"; mkdir -p "$st"
  run_script h3 "
    stop_record_daemon() { RECORD_DAEMON_TRAP_ARMED=0; return 6; }
    run_bundle_arm '$st' 'ad/cell-3'
    echo '{\"verdict\": \"STAGED\"}' > '$st/run-manifest.json'
    RECORD_DAEMON_TRAP_ARMED=1"
  assert_eq "status is the teardown's" "6" "$SCRIPT_RC"
  assert_eq "the run's own verdict is kept" "STAGED" "$(jq -r .verdict "$TMP/h3-runs/ad/cell-3/run-manifest.json" 2>/dev/null)"
  assert_eq "exit_code is the status the runner exits with, not the 0 the trap saw" "6" "$(jq -r .exit_code "$TMP/h3-runs/ad/cell-3/run-manifest.json" 2>/dev/null)"

  echo "== exit status 0 with no verdict is not a success =="
  st="$TMP/h4-staging"; mkdir -p "$st"
  run_script h4 "run_bundle_arm '$st' 'ad/cell-4'"
  assert_eq "the runner exits 1" "1" "$SCRIPT_RC"
  assert_eq "…and exit_code says 1" "1" "$(jq -r .exit_code "$TMP/h4-runs/ad/cell-4/run-manifest.json" 2>/dev/null)"
  assert_contains "error_detail names a signal" "fatal signal" "$(jq -r .error_detail "$TMP/h4-runs/ad/cell-4/run-manifest.json" 2>/dev/null)"
  assert_contains "…and an expansion abort" "expansion abort" "$(jq -r .error_detail "$TMP/h4-runs/ad/cell-4/run-manifest.json" 2>/dev/null)"

  echo "== a set -u abort after arm exits non-zero (review #2223 F1) =="
  # bash 3.2 hands an EXIT trap \$? = 0 for an unbound variable; base run-cell.sh
  # exited 1 there, and the handler must not turn that into a success.
  st="$TMP/h7-staging"; mkdir -p "$st"
  run_script h7 "
    run_bundle_arm '$st' 'ad/cell-7'
    abort_here() { : \"\$NOT_SET_ANYWHERE\"; }
    abort_here
    echo unreachable"
  b="$TMP/h7-runs/ad/cell-7"
  assert_eq "the runner exits 1" "1" "$SCRIPT_RC"
  assert_contains "…it really was the unbound variable" "NOT_SET_ANYWHERE: unbound variable" "$(cat "$TMP/h7.out")"
  assert_eq "exit_code is 1" "1" "$(jq -r .exit_code "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "failed_at marks the line as only the enclosing statement" "enclosing" "$(jq -r .failed_at.line_kind "$b/run-manifest.json" 2>/dev/null)"

  echo "== a set -e abort inside a function: command exact, line only enclosing (F3) =="
  st="$TMP/h8-staging"; mkdir -p "$st"
  run_script h8 "
    run_bundle_arm '$st' 'ad/cell-8'
    fails_inside() {
      local x=1
      false
    }
    fails_inside"
  b="$TMP/h8-runs/ad/cell-8"
  assert_eq "status is the failing command's" "1" "$SCRIPT_RC"
  assert_eq "failed_at.command is the command" "false" "$(jq -r .failed_at.command "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "failed_at.line_kind is enclosing" "enclosing" "$(jq -r .failed_at.line_kind "$b/run-manifest.json" 2>/dev/null)"

  echo "== a set -e abort at the top level names the command's own line (finding 2) =="
  # bash 5.3 reports BASH_LINENO[0] = 1 inside an EXIT trap, whatever ended the
  # run, so failed_at named the line before the first command.
  st="$TMP/h12-staging"; mkdir -p "$st"
  run_script h12 "
    run_bundle_arm '$st' 'ad/cell-12'
    : a command before the one that fails
    false"
  b="$TMP/h12-runs/ad/cell-12"
  assert_eq "status is the failing command's" "1" "$SCRIPT_RC"
  assert_eq "failed_at.text is the command's own line" "false" "$(jq -r .failed_at.text "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "failed_at.command is the command" "false" "$(jq -r .failed_at.command "$b/run-manifest.json" 2>/dev/null)"

  echo "== the multi rig's fallback verdict reads each adapter's exit reason =="
  # run-cell-multi.sh's drivers write <staging>/<adapter>/driver.exit-reason and
  # its own manifest carries driver_exit_reasons; the fallback must match.
  st="$TMP/h11-staging"; mkdir -p "$st/a"; echo "done" > "$st/a/driver.exit-reason"
  run_script h11 "
    run_bundle_arm '$st' '_multi/s-11' '{\"scenario\": \"s\", \"cross_adapter\": [\"a\", \"b\"]}'
    exit 2"
  m="$TMP/h11-runs/_multi/s-11/run-manifest.json"
  assert_eq "driver_exit_reasons per adapter" '{"a":"done","b":"missing"}' "$(jq -c .driver_exit_reasons "$m" 2>/dev/null)"
  assert_eq "…and no single-driver field" "absent" "$(jq -e 'has("driver_exit_reason")' "$m" >/dev/null 2>&1 && echo present || echo absent)"
  assert_eq "the single rig still gets driver_exit_reason" "missing" "$(jq -r .driver_exit_reason "$TMP/h1-runs/ad/cell-1/run-manifest.json" 2>/dev/null)"

  echo "== a bundle path that already exists is refused, not merged into =="
  st="$TMP/h6-staging"; mkdir -p "$st" "$TMP/h6-runs/ad/cell-6"
  run_script h6 "run_bundle_arm '$st' 'ad/cell-6' || { echo refused-rc=\$?; exit 9; }"
  assert_contains "arm refuses" "refused-rc=1" "$(cat "$TMP/h6.out")"
  assert_contains "…and says why" "already exists" "$(cat "$TMP/h6.out")"

  echo "== an unparseable manifest is not a verdict =="
  st="$TMP/h5-staging"; mkdir -p "$st"
  run_script h5 "run_bundle_arm '$st' 'ad/cell-5'; printf '{\"verdict\": \"STA' > '$st/run-manifest.json'; exit 1"
  assert_eq "it becomes ERROR" "exited_without_verdict" "$(jq -r .error "$TMP/h5-runs/ad/cell-5/run-manifest.json" 2>/dev/null)"
  assert_eq "the original is kept aside" "present" "$(present "$TMP/h5-runs/ad/cell-5/run-manifest.json.unparseable")"
fi

# --- a fatal signal ----------------------------------------------------------------
if want signal; then
  echo "== a run killed by TERM exits 143; exit_code is the status the handler returned (finding 3) =="
  # bash re-raises the fatal signal once the EXIT handler returns, so the
  # process's real status is 128+15, and the handler is handed \$? = 0 (3.2.57
  # and 5.3.20 alike), so it cannot see the signal. exit_code is defined as what
  # the handler hands back: 1 for a run with no verdict, 0 for one whose verdict
  # was already written. These two rows pin that definition.
  for v in none staged; do
    st="$TMP/sig-$v-staging"; mkdir -p "$st"
    {
      printf 'set -euo pipefail\n'
      printf 'source %q\n' "$SRD" "$LIB"
      printf '%s\n' "run_bundle_arm '$st' 'ad/cell-sig'"
      [[ "$v" == staged ]] && printf '%s\n' "echo '{\"verdict\": \"STAGED\"}' > '$st/run-manifest.json'"
      printf '%s\n' ": > '$TMP/sig-$v.ready'" 'sleep 5'
    } > "$TMP/sig-$v.sh"
    env HOME="$TMP/home" HERDR_SESSION=qa-none IRRLICHT_ONBOARD_RUNS_DIR="$TMP/sig-$v-runs" \
      bash "$TMP/sig-$v.sh" > "$TMP/sig-$v.out" 2>&1 &
    pid=$!
    for _ in $(seq 1 200); do [[ -e "$TMP/sig-$v.ready" ]] && break; sleep 0.05; done
    if [[ ! -e "$TMP/sig-$v.ready" ]]; then
      fail "$v: the run reached its sleep" "a ready marker within 10 s" "none"; kill "$pid" 2>/dev/null; wait "$pid"
      continue
    fi
    kill -TERM "$pid"; wait "$pid"; rc=$?
    m="$TMP/sig-$v-runs/ad/cell-sig/run-manifest.json"
    assert_eq "$v: the process exits 143" "143" "$rc"
    if [[ "$v" == none ]]; then
      assert_eq "$v: exit_code is 1 (no verdict; the handler cannot see the signal)" "1" "$(jq -r .exit_code "$m" 2>/dev/null)"
      assert_contains "$v: error_detail names a fatal signal" "fatal signal" "$(jq -r .error_detail "$m" 2>/dev/null)"
    else
      assert_eq "$v: exit_code is 0 (the verdict was written before the signal)" "0" "$(jq -r .exit_code "$m" 2>/dev/null)"
      assert_eq "$v: the run's own verdict is kept" "STAGED" "$(jq -r .verdict "$m" 2>/dev/null)"
    fi
  done
fi

# --- a dead stdout pipe --------------------------------------------------------------
if want pipe; then
  echo "== a stdout reader that went away does not corrupt the verdict (F2) =="
  # bash 3.2 keeps the bytes a failed stdout write could not deliver and leaks
  # them into every later \$(…) of the handler. Both SIGPIPE dispositions: this
  # harness inherits IGNORE; a terminal gives DEFAULT, under which the runner's
  # next echo kills it (a fatal signal, so the EXIT trap still runs). The reader
  # takes arm's own first line, closes the pipe and leaves a marker; the run
  # polls for that marker and only then writes into the dead pipe.
  for disp in IGNORE DEFAULT; do
    st="$TMP/h9-$disp-staging"; mkdir -p "$st"
    gone="$TMP/h9-$disp.gone"
    {
      printf 'set -euo pipefail\n'
      printf 'source %q\n' "$SRD" "$LIB"
      printf '%s\n' "run_bundle_arm '$st' 'ad/cell-9'" \
        "for t in \$(seq 1 500); do [[ -e '$gone' ]] && break; sleep 0.01; done" \
        "[[ -e '$gone' ]] || { echo 'the reader never went away' >&2; exit 99; }" \
        'echo "the reader went away after $t tick(s)" >&2' \
        'for i in $(seq 1 3000); do echo "line $i of a run whose reader has gone"; done' 'exit 7'
    } > "$TMP/h9-$disp.sh"
    env HOME="$TMP/home" HERDR_SESSION=qa-none IRRLICHT_ONBOARD_RUNS_DIR="$TMP/h9-$disp-runs" \
      perl -e '$SIG{PIPE} = shift; exec @ARGV' "$disp" bash "$TMP/h9-$disp.sh" 2> "$TMP/h9-$disp.err" |
      { head -c 1 > /dev/null; exec <&-; : > "$gone"; }
    b="$TMP/h9-$disp-runs/ad/cell-9"
    assert_contains "$disp: the run wrote only after its reader had gone" "the reader went away after" "$(cat "$TMP/h9-$disp.err")"
    assert_eq "$disp: the bundle manifest parses, with the fallback verdict" "ERROR exited_without_verdict" \
      "$(jq -r '"\(.verdict) \(.error)"' "$b/run-manifest.json" 2>/dev/null || echo "<unparseable or missing>")"
    assert_eq "$disp: no stray stdout text inside failed_at" "clean" \
      "$(grep -Eq 'run bundle: |line [0-9]+ of a run' <<<"$(jq -r '.failed_at | tostring' "$b/run-manifest.json" 2>/dev/null)" && echo polluted || echo clean)"
    # The stale bytes are flushed into the handler's log, not into a capture:
    # BASH_COMMAND is the unexpanded `echo "line $i …"`, the expanded text is
    # what a leak looks like.
    assert_eq "$disp: the evidence was copied" "present" "$(present "$b/exit-handler.log")"
    if [[ "$disp" == DEFAULT ]]; then
      # The PIPE trap run_bundle_arm sets: the run ends AT the dead write with a
      # SIGPIPE death's status, through the handler, and says why.
      assert_eq "$disp: exit_code is 141, the run's real status" "141" "$(jq -r .exit_code "$b/run-manifest.json" 2>/dev/null)"
      assert_contains "$disp: error_detail says the stdout reader went away" "stdout reader went away" \
        "$(jq -r .error_detail "$b/run-manifest.json" 2>/dev/null)"
      assert_eq "$disp: failed_at names no line (the dead write's is not recoverable)" "unknown null" \
        "$(jq -r '"\(.failed_at.line_kind) \(.failed_at.line)"' "$b/run-manifest.json" 2>/dev/null)"
    fi
  done

  echo "== after arm, children still get SIGPIPE at its default =="
  # Why the PIPE trap is `exit 141` and not '': an ignored signal is inherited
  # through exec, a caught one is reset (measured: perl saw IGNORE under '').
  # Each run is started with its disposition pinned (run_script), never the
  # caller's: CI starts this suite with SIGPIPE ignored.
  for disp in DEFAULT IGNORE; do
    st="$TMP/h14-$disp-staging"; mkdir -p "$st"
    RUN_SCRIPT_SIGPIPE=$disp run_script "h14-$disp" "
      run_bundle_arm '$st' 'ad/cell-14-$disp'
      perl -e 'print \"child-sigpipe=\", (\$SIG{PIPE} || \"DEFAULT\"), \"\\n\"'
      echo '{\"verdict\": \"STAGED\"}' > '$st/run-manifest.json'"
  done
  assert_contains "a child of the runner sees SIGPIPE at DEFAULT" "child-sigpipe=DEFAULT" "$(cat "$TMP/h14-DEFAULT.out")"
  # A lock, not the lib's doing: a runner started with SIGPIPE ignored cannot
  # trap it (bash refuses silently), so its children inherit the ignore.
  assert_contains "…while a runner started with SIGPIPE ignored passes the ignore on (bash cannot trap it)" \
    "child-sigpipe=IGNORE" "$(cat "$TMP/h14-IGNORE.out")"
fi

# --- failed_at's decision, input by input -------------------------------------------
if want locate; then
  echo "== _run_bundle_failed_at names a line only when it can check it =="
  # A main script with known lines: the decision reads <file>'s line text.
  fx="$TMP/locate-main.sh"
  printf '%s\n' '#!/usr/bin/env bash' 'set -euo pipefail' 'step_one "$A"   ||   exit 1' 'false' 'call_into_lib arg' > "$fx"
  # shellcheck source=run-bundle.sh
  loc() { (source "$LIB"; _run_bundle_failed_at "$@" | jq -r '"\(.line_kind) \(.line) \(.line_source) \(.text)"'); }
  assert_eq "lineno, top-level exit, its line holds the command" 'exit 3 bash_lineno step_one "$A"   ||   exit 1' \
    "$(loc lineno 2 'exit 1' 3 '' '' '' '' "$fx" 0)"
  assert_eq "lineno, top-level exit, a line that does not hold it (5.3's 1) -> unknown" "unknown null bash_lineno " \
    "$(loc lineno 2 'exit 1' 1 '' '' '' '' "$fx" 0)"
  assert_eq "lineno, a top-level set -e abort -> that line, enclosing" "enclosing 4 bash_lineno false" \
    "$(loc lineno 2 'false' 4 '' '' '' '' "$fx" 0)"
  # 3.2 reports an abort inside a compound statement at the compound's line, and
  # a run that fell off the end at a line past it: neither holds the command.
  assert_eq "lineno, a non-exit ending on a line that does not hold it -> unknown" "unknown null bash_lineno " \
    "$(loc lineno 2 'false' 3 '' '' '' '' "$fx" 0)"
  assert_eq "lineno, a line past the end of the file -> unknown" "unknown null bash_lineno " \
    "$(loc lineno 2 'echo next' 9 '' '' '' '' "$fx" 0)"
  assert_eq "debug, the record's command is the exiting one -> exit" 'exit 3 debug_trap step_one "$A"   ||   exit 1' \
    "$(loc debug 2 'exit 1' 1 3 'exit 1' '' '' "$fx" 0)"
  # The record is of `step_one`, whose line also holds `exit 1`: the line may
  # even be right, but a record of another command means the DEBUG events did
  # not fall the way the probe measured, so nothing about it is trusted.
  assert_eq "debug, the record holds another command -> unknown" "unknown null debug_trap " \
    "$(loc debug 2 'exit 1' 1 3 'step_one "$A"' '' '' "$fx" 0)"
  assert_eq "debug, the record's line does not hold the command -> unknown" "unknown null debug_trap " \
    "$(loc debug 2 'exit 1' 1 1 'exit 1' '' '' "$fx" 0)"
  assert_eq "debug, whitespace is ignored (BASH_COMMAND reprints its own spacing)" 'enclosing 3 debug_trap step_one "$A"   ||   exit 1' \
    "$(loc debug 2 'step_one "$A"' 1 3 'step_one "$A"' '' '' "$fx" 0)"
  assert_eq "inside a function: the main script's call line, enclosing" "enclosing 5 call_stack call_into_lib arg" \
    "$(loc debug 3 'exit 6' 1 '' '' 5 call_into_lib "$fx" 0)"
  assert_eq "inside a function: a call line that does not name the function -> unknown" "unknown null call_stack " \
    "$(loc lineno 3 'exit 6' 9 '' '' 4 call_into_lib "$fx" 0)"
  assert_eq "a dead stdout -> unknown, whatever else says" "unknown null none " \
    "$(loc lineno 2 'exit 1' 3 '' '' '' '' "$fx" 1)"
  assert_eq "no line source for this bash -> unknown" "unknown null none " \
    "$(loc none 2 'exit 1' 3 3 'exit 1' '' '' "$fx" 0)"
fi

# --- the line-source probe ------------------------------------------------------------
if want probe; then
  echo "== the probe picks a line source from what \$BASH really does =="
  # A fake \$BASH answers the probe's two questions as a given version would.
  fake() {   # <name> <lineno-answer> <debug-answer> — prints the path
    printf '#!/usr/bin/env bash\ncase "$2" in lineno) printf "%%s\\n" %q ;; debug) printf "%%s\\n" %q ;; esac\n' "$2" "$3" > "$TMP/fakebash-$1"
    chmod +x "$TMP/fakebash-$1"; printf '%s\n' "$TMP/fakebash-$1"
  }
  # shellcheck source=run-bundle.sh
  probe() { (source "$LIB"; BASH="$1" _run_bundle_probe_line_mode); }
  assert_eq "an EXIT trap that reports the exit's line -> lineno" "lineno" "$(probe "$(fake a at=5 'ps=0 1 0')")"
  assert_eq "one that reports 1, with a DEBUG record that works -> debug" "debug" "$(probe "$(fake b at=1 $'ps=0 1 0\nat=5')")"
  assert_eq "…but a DEBUG trap that resets PIPESTATUS (3.2) -> none" "none" "$(probe "$(fake c at=1 $'ps=0\nat=5')")"
  assert_eq "…and a DEBUG record that misses the exit line -> none" "none" "$(probe "$(fake d at=1 $'ps=0 1 0\nat=1')")"
  # A DEBUG trap the runner set before arm is kept, and failed_at goes without
  # a line rather than replacing it. A fake $BASH makes arm pick debug on any
  # bash, so this runs under 3.2 too.
  dbg="$(fake e at=1 $'ps=0 1 0\nat=5')"
  st="$TMP/dbg1-staging"; mkdir -p "$st"
  run_script dbg1 "
    trap 'OTHER_DEBUG=1' DEBUG
    BASH='$dbg'
    run_bundle_arm '$st' 'ad/cell-dbg1'
    echo \"after-arm: \$(trap -p DEBUG)\"
    echo \"mode=\$RUN_BUNDLE_LINE_MODE\"
    echo '{\"verdict\": \"STAGED\"}' > '$st/run-manifest.json'"
  assert_contains "a DEBUG trap the runner set is still the one after arm" "after-arm: trap -- 'OTHER_DEBUG=1' DEBUG" "$(cat "$TMP/dbg1.out")"
  assert_contains "…arm says failed_at will name no line" "a DEBUG trap is already set" "$(cat "$TMP/dbg1.out")"
  assert_contains "…and picks no line source" "mode=none" "$(cat "$TMP/dbg1.out")"
  st="$TMP/dbg2-staging"; mkdir -p "$st"
  run_script dbg2 "
    BASH='$dbg'
    run_bundle_arm '$st' 'ad/cell-dbg2'
    echo \"after-arm: \$(trap -p DEBUG)\"
    echo \"mode=\$RUN_BUNDLE_LINE_MODE\"
    echo '{\"verdict\": \"STAGED\"}' > '$st/run-manifest.json'"
  assert_contains "with no DEBUG trap set, arm installs its recorder" "after-arm: trap -- '_RUN_BUNDLE_AT_U=" "$(cat "$TMP/dbg2.out")"
  assert_contains "…and picks debug" "mode=debug" "$(cat "$TMP/dbg2.out")"

  # The real bash under test. The two measured versions must pick their own.
  real="$(probe "$(command -v bash)")"
  echo "  (bash $(bash -c 'printf %s "$BASH_VERSION"') picks: $real)"
  case "$(bash -c 'printf %s "${BASH_VERSINFO[0]}.${BASH_VERSINFO[1]}"')" in
    3.2) assert_eq "bash 3.2 picks lineno (measured on 3.2.57)" "lineno" "$real" ;;
    5.3) assert_eq "bash 5.3 picks debug (measured on 5.3.20)" "debug" "$real" ;;
    *) assert_contains "an unmeasured bash picks some source or none" "$real" "lineno debug none" ;;
  esac
fi

# --- the hand-over seam in spawn-record-daemon.sh -----------------------------------
if want handover; then
  echo "== the daemon lib's disarm leaves the run-bundle handler armed =="
  st="$TMP/ho-staging"; mkdir -p "$st"
  run_script ho "
    run_bundle_arm '$st' 'ad/cell-ho'
    RECORD_DAEMON_TRAP_ARMED=1
    record_daemon_disarm_exit_trap
    echo \"armed=\$RECORD_DAEMON_TRAP_ARMED trap=[\$(trap -p EXIT)]\"
    exit 0"
  assert_contains "the daemon's teardown is marked done" "armed=0" "$(cat "$TMP/ho.out")"
  assert_contains "the EXIT trap is still the handler" "trap=[trap -- 'run_bundle_on_exit' EXIT]" "$(cat "$TMP/ho.out")"
  assert_eq "so the exit after the stop still bundles" "present" "$(present "$TMP/ho-runs/ad/cell-ho/run-manifest.json")"

  echo "== without a handler the lib behaves exactly as before =="
  run_script ho2 "
    RECORD_DAEMON_EXIT_HANDLER=''
    trap 'echo old' EXIT
    record_daemon_disarm_exit_trap
    echo \"trap=[\$(trap -p EXIT)]\""
  assert_contains "disarm clears the trap" "trap=[]" "$(cat "$TMP/ho2.out")"
fi

# --- what the copy leaves out -------------------------------------------------------
if want exclude; then
  echo "== the copy leaves out the agent homes, the config backup and the mock binary =="
  st="$TMP/ex-staging"
  mkdir -p "$st/codex-home" "$st/managed-file-backup" "$st/recordings" "$st/cwd/notes-home" \
    "$st/codex/codex-home" "$st/codex/other-home"
  echo secret > "$st/codex-home/auth.json"
  echo '{"env":{"KEY":"x"}}' > "$st/managed-file-backup/1"
  echo bin > "$st/mock-server"
  echo '{}' > "$st/recordings/r.jsonl"
  echo kept > "$st/cwd/notes-home/a.txt"
  echo secret > "$st/codex/codex-home/auth.json"
  echo kept > "$st/codex/other-home/b.txt"
  echo log > "$st/.hidden.log"
  run_script ex "run_bundle_arm '$st' 'ad/cell-ex'; exit 1"
  b="$TMP/ex-runs/ad/cell-ex"
  assert_eq "<adapter>-home is left out" "absent" "$(present "$b/codex-home")"
  assert_eq "<a>/<a>-home (multi) is left out" "absent" "$(present "$b/codex/codex-home")"
  assert_eq "managed-file-backup is left out" "absent" "$(present "$b/managed-file-backup")"
  assert_eq "mock-server is left out" "absent" "$(present "$b/mock-server")"
  assert_eq "evidence is copied" "present" "$(present "$b/recordings/r.jsonl")"
  assert_eq "a *-home an agent made in its cwd is evidence, kept" "present" "$(present "$b/cwd/notes-home/a.txt")"
  assert_eq "a depth-2 *-home that is not <parent>-home is kept" "present" "$(present "$b/codex/other-home/b.txt")"
  assert_eq "dotfiles are copied" "present" "$(present "$b/.hidden.log")"
  assert_eq "the manifest lists exactly what was left out" \
    "codex-home,codex/codex-home,managed-file-backup,mock-server" \
    "$(jq -r '.bundle_excluded | sort | join(",")' "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "no secret reached the bundle" "" "$(grep -rl secret "$b" 2>/dev/null)"
fi

# --- agent CLI versions ---------------------------------------------------------------
if want versions; then
  echo "== the end version is re-read, and unknown stays unknown =="
  printf '#!/bin/sh\necho "codex-cli 7.7.8"\n' > "$TMP/bin/codex"; chmod +x "$TMP/bin/codex"
  printf '#!/bin/sh\ntouch %q\necho 1.0\n' "$TMP/claude-app-ran" > "$TMP/bin/Claude.app"; chmod +x "$TMP/bin/Claude.app"
  st="$TMP/v-staging"; mkdir -p "$st"
  echo '{"cli_bin":"codex","cli_version":"7.7.7","ver_field":"2"}' > "$st/codex.json"
  echo '{"cli_bin":"Claude.app","cli_version":"","ver_field":"1"}' > "$st/desktop.json"
  echo '{"cli_bin":"no-such-cli-2223","cli_version":"1.0.0","ver_field":"1"}' > "$st/gone.json"
  mkdir -p "$st/v1"; run_script v1 "run_bundle_arm '$st/v1' 'ad/v1'; run_bundle_track_cli codex '$st/codex.json'; exit 1"
  m="$TMP/v1-runs/ad/v1/run-manifest.json"
  assert_eq "start is precheck's" "7.7.7" "$(jq -r .agent_cli_version_start "$m" 2>/dev/null)"
  assert_eq "end is re-read through precheck's own arm" "7.7.8" "$(jq -r .agent_cli_version_end "$m" 2>/dev/null)"
  mkdir -p "$st/v2"; run_script v2 "run_bundle_arm '$st/v2' 'ad/v2'; run_bundle_track_cli claudecode '$st/desktop.json'; exit 1"
  m="$TMP/v2-runs/ad/v2/run-manifest.json"
  assert_eq "nothing measured at the start reads unknown" "unknown" "$(jq -r .agent_cli_version_start "$m" 2>/dev/null)"
  assert_eq "…and at the end" "unknown" "$(jq -r .agent_cli_version_end "$m" 2>/dev/null)"
  assert_eq "…and no app was executed" "absent" "$(present "$TMP/claude-app-ran")"
  mkdir -p "$st/v3"; run_script v3 "run_bundle_arm '$st/v3' 'ad/v3'; run_bundle_track_cli gone '$st/gone.json'; exit 1"
  m="$TMP/v3-runs/ad/v3/run-manifest.json"
  assert_eq "an end version that cannot be read is unknown, not the start value" "unknown" "$(jq -r .agent_cli_version_end "$m" 2>/dev/null)"
  assert_contains "…and says so" "could not re-read the gone CLI version" "$(cat "$TMP/v3.out")"
  mkdir -p "$st/v4"; run_script v4 "run_bundle_arm '$st/v4' 'ad/v4'; run_bundle_track_cli codex '$st/codex.json'; run_bundle_track_cli gone '$st/gone.json'; exit 1"
  m="$TMP/v4-runs/ad/v4/run-manifest.json"
  assert_eq "several CLIs are keyed by adapter" '{"codex":"7.7.8","gone":"unknown"}' "$(jq -c .agent_cli_versions_end "$m" 2>/dev/null)"
  assert_eq "…and the singular field is absent" "null" "$(jq -c .agent_cli_version_end "$m" 2>/dev/null)"
fi

echo ""
if [[ "$ran" -eq 0 ]]; then
  echo "run-bundle_test: RUN_BUNDLE_TEST_ONLY='$ONLY' matched no section — refusing to report a pass" >&2
  exit 1
fi
if [[ "$fails" -eq 0 ]]; then
  echo "run-bundle_test: ALL PASS"
else
  echo "run-bundle_test: $fails FAILED" >&2
  exit 1
fi
