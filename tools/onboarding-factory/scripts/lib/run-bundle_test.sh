#!/usr/bin/env bash
# run-bundle_test.sh — unit tests for lib/run-bundle.sh (#2223).
#
# run-cell-bundle_test.sh proves the bundle lands through each real runner; this
# file pins the lib's own contracts, each of which a whole-rig run could pass
# by accident:
#   - prune removes an expired bundle, and says so loudly when it cannot look;
#   - the handler runs the mock teardown, then the daemon's, then copies, and a
#     failing teardown never skips the copy;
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
run_script() {
  local name="$1" body="$2"
  {
    printf 'set -euo pipefail\n'
    printf 'source %q\n' "$SRD"
    printf 'source %q\n' "$LIB"
    printf '%s\n' "$body"
  } > "$TMP/$name.sh"
  env HOME="$TMP/home" HERDR_SESSION=qa-none IRRLICHT_ONBOARD_RUNS_DIR="$TMP/$name-runs" \
    PATH="$TMP/bin:$PATH" bash "$TMP/$name.sh" > "$TMP/$name.out" 2>&1
  SCRIPT_RC=$?
}
mkdir -p "$TMP/home" "$TMP/bin"

# --- prune ---------------------------------------------------------------------
if want prune; then
  echo "== prune removes an expired bundle and only that =="
  root="$TMP/prune-root"
  mkdir -p "$root/claudecode/old-run" "$root/claudecode/old-not-a-bundle" "$root/claudecode/fresh-run" \
    "$root/claudecode/old-run-deeper/nested"
  echo '{}' > "$root/claudecode/old-run/run-manifest.json"
  echo '{}' > "$root/claudecode/fresh-run/run-manifest.json"
  echo '{}' > "$root/claudecode/old-run-deeper/nested/run-manifest.json"
  # 2020-01-01: far past any KEEP_DAYS default, and `touch -t` is the spelling
  # both BSD and GNU touch accept.
  touch -t 202001010000 "$root/claudecode/old-run" "$root/claudecode/old-not-a-bundle" \
    "$root/claudecode/old-run-deeper/nested"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "prune reports success" "rc=0" "$out"
  assert_eq "the expired bundle is GONE" "absent" "$(present "$root/claudecode/old-run")"
  assert_eq "an expired dir with no run-manifest.json is kept (not ours)" "present" "$(present "$root/claudecode/old-not-a-bundle")"
  assert_eq "a fresh bundle is kept" "present" "$(present "$root/claudecode/fresh-run")"
  assert_eq "nothing deeper than <root>/<x>/<run> is touched" "present" "$(present "$root/claudecode/old-run-deeper/nested")"
  assert_contains "the removal is reported" "pruned 1 bundle" "$out"

  echo "== a KEEP_DAYS that is not a whole number prunes NOTHING, loudly =="
  mkdir -p "$root/x/old2"; echo '{}' > "$root/x/old2/run-manifest.json"; touch -t 202001010000 "$root/x/old2"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; IRRLICHT_ONBOARD_RUNS_KEEP_DAYS=" 30days" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "the refusal names the value" "is not a whole number" "$out"
  assert_contains "the refusal is a non-zero return" "rc=1" "$out"
  assert_eq "nothing was removed" "present" "$(present "$root/x/old2")"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; IRRLICHT_ONBOARD_RUNS_KEEP_DAYS="" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "an EMPTY KEEP_DAYS is refused too" "is not a whole number" "$out"

  echo "== prune never removes the current run's bundle, however old it reads =="
  mkdir -p "$root/y/current"; echo '{}' > "$root/y/current/run-manifest.json"; touch -t 202001010000 "$root/y/current"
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
  mkdir -p "$root/z/old3"; echo '{}' > "$root/z/old3/run-manifest.json"; touch -t 202001010000 "$root/z/old3"
  # shellcheck source=run-bundle.sh
  out="$( (source "$LIB"; PATH="$TMP/badfind:$PATH" run_bundle_prune "$root"; echo "rc=$?") 2>&1)"
  assert_contains "the failure is reported with find's own words" "could not look under $root (find exit 1: find: simulated failure)" "$out"
  assert_contains "and returns non-zero" "rc=1" "$out"
  assert_eq "the expired bundle is still there (nothing was guessed)" "present" "$(present "$root/z/old3")"
fi

# --- handler order ---------------------------------------------------------------
if want handler; then
  echo "== the handler: mock teardown, then the daemon's, then the copy =="
  st="$TMP/h1-staging"; mkdir -p "$st"
  run_script h1 "
    mock_down() { echo mock >> '$TMP/h1.order'; }
    stop_record_daemon() { echo daemon >> '$TMP/h1.order'; echo sigint > '$st/daemon.shutdown'; RECORD_DAEMON_TRAP_ARMED=0; return 0; }
    run_bundle_arm '$st' 'ad/cell-1'
    RUN_BUNDLE_PRE_TEARDOWN=mock_down
    RECORD_DAEMON_TRAP_ARMED=1
    exit 3"
  b="$TMP/h1-runs/ad/cell-1"
  assert_eq "the run's own status is kept" "3" "$SCRIPT_RC"
  assert_eq "teardown order" "mock daemon" "$(tr '\n' ' ' < "$TMP/h1.order" 2>/dev/null | sed 's/ $//')"
  assert_eq "the daemon's last word reached the bundle (copied AFTER the stop)" "sigint" "$(cat "$b/daemon.shutdown" 2>/dev/null)"
  assert_eq "a run with no verdict gets ERROR" "ERROR" "$(jq -r .verdict "$b/run-manifest.json" 2>/dev/null)"
  assert_eq "failed_at is the line that exited" "exit 3" "$(jq -r .failed_at.text "$b/run-manifest.json" 2>/dev/null)"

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

  echo "== exit status 0 with no verdict is named as a probable signal =="
  st="$TMP/h4-staging"; mkdir -p "$st"
  run_script h4 "run_bundle_arm '$st' 'ad/cell-4'"
  assert_contains "error_detail says why a 0 without a verdict is suspect" "killed by a signal" \
    "$(jq -r .error_detail "$TMP/h4-runs/ad/cell-4/run-manifest.json" 2>/dev/null)"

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
