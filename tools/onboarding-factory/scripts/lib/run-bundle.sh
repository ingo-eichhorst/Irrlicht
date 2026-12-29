#!/usr/bin/env bash
# run-bundle.sh — a durable evidence bundle for every onboarding run (#2223).
#
# A run's evidence used to live only in its staging dir,
# $REPO_ROOT/.build/refresh/<adapter>/<cell>-<ts>, which is inside the worktree
# and gitignored, so it disappeared with the worktree. promote-recording.sh's
# allow-list keeps none of it (driver logs, daemon.log, teardown timings, the
# run manifest). And a run that failed late, at run-cell.sh's
# `replay_one … || exit 1`, wrote no run-manifest.json at all. This lib copies
# the staging dir out to
#
#   ${IRRLICHT_ONBOARD_RUNS_DIR:-$HOME/.local/state/irrlicht-onboard/runs}/<subpath>/
#
# on EVERY exit of the runner that arms it, and makes sure that copy carries a
# verdict. <subpath> is the staging dir's own path under .build/refresh:
# <adapter>/<folder>-<ts> for run-cell.sh, _multi/<scenario>-<ts>-<pid> for
# run-cell-multi.sh. The root is NOT derived from XDG_STATE_HOME on purpose: the
# opencode-v2 column's prerequisites have the operator export XDG_STATE_HOME as
# the OpenCode sandbox's own state dir, and the bundles would land in it.
#
# The bundle is local evidence and is never committed: it holds pane text,
# driver logs and home paths, and the repo is public. Nothing here touches
# replaydata/ or the promote path.
#
# WHICH EXITS. The handler is armed once the staging dir exists. A runner's
# refusals before that point (argument and recipe lint, the runtime block,
# precheck) stage nothing, so they leave no bundle. From staging on, every exit
# runs the handler, including the ones after the explicit stop_record_daemon:
# spawn-record-daemon.sh used to own the EXIT trap outright and clear it with
# `trap - EXIT` mid-run, which is exactly what left the replay exit unguarded.
# It now leaves the trap alone when RECORD_DAEMON_EXIT_HANDLER names a handler,
# and flips RECORD_DAEMON_TRAP_ARMED instead (see that lib's header).
# run-cell-bundle_test.sh exits through each window and asserts a bundle:
# before the daemon is armed, while it is armed, after the explicit stop, and
# the clean STAGED path.
#
# A stdout reader that goes away (`run-cell.sh … | head`) is one more exit.
# With SIGPIPE at its default, the runner's next write kills it, and bash 5.3
# does not run the EXIT trap for that death (3.2.57 does): no bundle, the
# daemon left running, the agent config left modified (review of PR #2242,
# reproduced). So run_bundle_arm traps PIPE to `exit 141`: the write fails, the
# trap ends the run with the status a SIGPIPE death has, and the EXIT handler
# runs. Measured on 3.2.57 and 5.3.20, a dead reader, SIGPIPE at DEFAULT:
#   no trap           3.2: rc 141, handler runs   5.3: rc 141, handler SKIPPED
#   trap '' PIPE      rc 1, handler runs; every child inherits SIGPIPE ignored
#                     (perl saw IGNORE, `yes | head` printed "Broken pipe"), and
#                     a write whose errexit is suppressed (`f || …`) lets the
#                     run go on, 3.2 flushing the stale bytes into later writes
#   trap 'exit 141'   rc 141, handler runs, the run stops at that write, and
#                     children keep SIGPIPE at DEFAULT (a caught signal is reset
#                     on exec and in subshells)
# A shell started with SIGPIPE ignored cannot trap it (bash refuses silently);
# there a dead write fails with EPIPE and set -e ends the run, which
# run-bundle_test.sh's pipe section covers as its IGNORE row.
#
# WHAT THE HANDLER DOES, in this order. The order is the point:
#   1. The teardowns a runner registered with run_bundle_add_teardown, last
#      registered first (run-cell.sh's mock).
#   2. stop_record_daemon, if the daemon lib still has it armed — so daemon.log
#      and daemon.shutdown are final and the user's agent config is restored
#      BEFORE anything is copied. Never twice: the explicit stop disarms it.
#   3. A verdict. If the run wrote no run-manifest.json, write one with
#      verdict ERROR, error exited_without_verdict, and failed_at (below).
#      Keyed on the missing manifest, never on the exit status, which cannot
#      tell (see run_bundle_on_exit).
#   4. Copy staging into the bundle, then stamp the manifest (below) and copy
#      the stamped manifest in. A failed copy is a loud warning; it never
#      changes the exit status and never blocks step 2.
#
# FAILED_AT names where a verdict-less run ended: file (the runner's own
# script), line, command (the exact command, $BASH_COMMAND), text (that line's
# source), line_kind and line_source. bash cannot be asked the same way on
# every version: inside an EXIT trap, 3.2.57 reports BASH_LINENO[0] = the line
# of a top-level `exit`, and 5.3.20 reports 1 for every ending (the shebang).
# So run_bundle_arm runs $BASH on a five-line probe once and picks a source:
#   bash_lineno — BASH_LINENO[0] passed the probe (3.2.57);
#   debug_trap  — a DEBUG trap records the last two top-level commands. When
#                 the EXIT trap fires at the top level, bash runs one more
#                 DEBUG event for the trap's own command, carrying the exiting
#                 command's text and a wrong line (1 on 5.3.20, the enclosing
#                 statement on 3.2.57), so the previous slot is the real one.
#                 Used only when the probe saw that slot name the exit line AND
#                 PIPESTATUS survive the trap: 3.2.57 resets PIPESTATUS to the
#                 trap's own status, which a runner reading it would see;
#                 5.3.20 keeps it;
#   call_stack  — the run ended inside a function: line is where the main
#                 script called it (BASH_LINENO's outer frames are right on
#                 both versions; only frame 0 is broken on 5.3);
#   none        — no source applies.
# line_kind says how far to trust line and text:
#   exit      — an explicit top-level `exit`: line and text are its own;
#   enclosing — line is the main script's statement the run was in when it
#               ended: the command's own line for a top-level set -e abort or
#               signal, or the call into the function the run ended in. Only
#               command is exact;
#   unknown   — no line could be checked: line is null and text empty. Never a
#               guess: a line is used only if its text holds the command (or,
#               for call_stack, the function's name), whitespace ignored, on
#               every source and every kind. So 3.2's report of the enclosing
#               compound statement for an abort inside one (`for …; do` for a
#               `false` in its body), or of a line past the end for a run that
#               fell off it, reads unknown. A dead stdout always reads unknown:
#               3.2 reports the enclosing loop and the PIPE trap's own
#               `exit 141`, 5.3's DEBUG record holds line 1.
#
# MANIFEST FIELDS it stamps onto whatever verdict the run wrote, in staging and
# in the bundle: run_id, started_at, ended_at (ISO-8601 UTC), exit_code,
# bundle_dir, bundle_excluded, and the agent CLI version read at both ends of
# the run. exit_code is the status the EXIT handler hands back to bash (see
# run_bundle_on_exit). That is the process's exit status on every exit but a
# fatal signal: bash re-raises TERM, HUP or INT after the handler returns, so
# the process then exits 128+N (143, 129, 130; measured on 3.2.57 and 5.3.20)
# while exit_code reads 1 (no verdict) or 0 (a verdict already written). The
# handler cannot tell: bash hands it $? = 0 for TERM and HUP on both versions,
# and for INT on 5.3. A dead stdout is not a signal death any more (above):
# exit_code and the process both read 141. One
# tracked CLI (run-cell.sh) gives agent_cli_version_start / _end as strings;
# several (run-cell-multi.sh) give agent_cli_versions_start / _end as objects
# keyed by adapter — the driver_exit_reason / driver_exit_reasons precedent.
# The start value is precheck.json's cli_version. The end value is RE-READ at
# exit through resolve_cli_version with precheck's own cli_bin and ver_field
# (copilot moved 1.0.77 → 1.0.78 mid-sweep in #1333). A version that cannot be
# read is "unknown", never the other end's value; a run whose precheck measured
# none (Desktop Local) executes nothing at exit.
#
# WHAT IS LEFT OUT of the copy, and listed in bundle_excluded:
#   <adapter>-home/ (and <a>/<a>-home/ in the multi rig) — the isolated agent
#       homes agent_home_isolate puts under staging. lib/agent-home.sh's header
#       names auth.json (codex) and .env (mistral-vibe) as living in such a home
#       once an operator seeds it.
#   managed-file-backup/ — spawn-record-daemon.sh's pre-run copy of the user's
#       real agent config (e.g. ~/.claude/settings.json). It is not evidence of
#       the run, and a settings file can carry secrets in its env block.
#   mock-server — run-cell.sh's freshly built mock binary.
# The bundle dir is created mode 700.
#
# RETENTION. Arming prunes bundles older than IRRLICHT_ONBOARD_RUNS_KEEP_DAYS
# (default 30), using a numeric -mtime, which BSD find (the runners'
# /usr/bin/find), GNU find and bfs all accept; relative dates are not portable.
# Only directories at exactly <root>/<x>/<run> whose run-manifest.json carries
# bundle_dir EQUAL to that directory's own path are removed: finalize stamps
# bundle_dir into the staging manifest too, and a bundle's subpath mirrors its
# staging dir's name, so a suffix match took a staging dir copied under the root
# for a bundle (review of PR #2242). find's names are read NUL-separated, so a
# name with a newline in it stays one name, and each must start with
# "<root>/". A root that is itself a symlink is descended (find -H). A KEEP_DAYS
# that is not a whole number, or a find that fails, is reported loudly and
# prunes nothing.
#
# Sourced as a library (functions only); MUST NOT call `set` at top level.

# shellcheck source=cli-version.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/cli-version.sh"

RUN_BUNDLE_STAGING=""
RUN_BUNDLE_DIR=""
RUN_BUNDLE_ID=""
RUN_BUNDLE_STARTED_AT=""
RUN_BUNDLE_ENVELOPE="{}"
# "<adapter><TAB><precheck.json>" per tracked CLI — bash 3.2 has no `declare -A`.
RUN_BUNDLE_CLI=()
RUN_BUNDLE_EXCLUDED=()
# Functions the handler runs before the daemon teardown, last added first
# (run_bundle_add_teardown).
RUN_BUNDLE_PRE_TEARDOWNS=()
# failed_at's line source for top-level endings (header): lineno | debug | none.
RUN_BUNDLE_LINE_MODE=none
# Set by the PIPE trap run_bundle_arm installs: the run ended on a dead stdout.
RUN_BUNDLE_STDOUT_GONE=0
# The debug_trap record: the last two top-level simple commands. $_ is put back
# as it was (an assignment-only trap clears it); every expansion is set -u safe.
_RUN_BUNDLE_AT_LINE="" _RUN_BUNDLE_AT_CMD="" _RUN_BUNDLE_AT_PREV_LINE="" _RUN_BUNDLE_AT_PREV_CMD="" _RUN_BUNDLE_AT_U=""
RUN_BUNDLE_DEBUG_TRAP='_RUN_BUNDLE_AT_U=${_-} _RUN_BUNDLE_AT_PREV_LINE=${_RUN_BUNDLE_AT_LINE-} _RUN_BUNDLE_AT_PREV_CMD=${_RUN_BUNDLE_AT_CMD-} _RUN_BUNDLE_AT_LINE=${LINENO-} _RUN_BUNDLE_AT_CMD=${BASH_COMMAND-}; : "${_RUN_BUNDLE_AT_U-}"'

# run_bundle_root — the bundle root, with no trailing slash: prune compares the
# paths find prints with the bundle_dir arm stamped, so both must spell the root
# the same way.
run_bundle_root() {
  local r="${IRRLICHT_ONBOARD_RUNS_DIR:-$HOME/.local/state/irrlicht-onboard/runs}"
  while [[ "$r" == */ && "$r" != / ]]; do r="${r%/}"; done
  printf '%s\n' "$r"
}

run_bundle_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

run_bundle_new_id() {
  local id
  id="$(uuidgen 2>/dev/null | tr '[:upper:]' '[:lower:]')"
  [[ -n "$id" ]] || id="$(date -u +%s)-$$-$RANDOM"
  printf '%s\n' "$id"
}

# run_bundle_prune <root> — remove bundles older than KEEP_DAYS. Returns 1, after
# saying why on stderr, when it could not look; that is never "nothing to prune".
run_bundle_prune() {
  local root="$1" keep="${IRRLICHT_ONBOARD_RUNS_KEEP_DAYS-30}" errf listf rc d n=0
  if [[ ! "$keep" =~ ^[0-9]+$ ]]; then
    echo "run-bundle: IRRLICHT_ONBOARD_RUNS_KEEP_DAYS='$keep' is not a whole number of days — NOT pruning $root" >&2
    return 1
  fi
  # One spelling, the one run_bundle_root gives: BSD find prints root//x/run
  # for a root given as root/, which no stamped bundle_dir equals.
  while [[ "$root" == */ && "$root" != / ]]; do root="${root%/}"; done
  [[ -d "$root" ]] || return 0
  errf="$(mktemp -t irr-bundle-prune.XXXXXX)" || {
    echo "run-bundle: WARNING — prune could not create a temp file; nothing was pruned under $root" >&2
    return 1
  }
  listf="$(mktemp -t irr-bundle-prune-list.XXXXXX)" || {
    rm -f "$errf"
    echo "run-bundle: WARNING — prune could not create a temp file; nothing was pruned under $root" >&2
    return 1
  }
  # -H descends a root that is itself a symlink (BSD find's default -P does not,
  # and then found nothing, rc 0). -print0 into a file, because a NUL cannot
  # live in a shell variable and a newline can live in a name.
  find -H "$root" -mindepth 2 -maxdepth 2 -type d -mtime "+$keep" -print0 >"$listf" 2>"$errf"
  rc=$?
  if [[ "$rc" -ne 0 ]]; then
    echo "run-bundle: WARNING — prune could not look under $root (find exit $rc: $(head -n1 "$errf")); nothing was pruned" >&2
    rm -f "$errf" "$listf"
    return 1
  fi
  rm -f "$errf"
  while IFS= read -r -d '' d; do
    # Never anything outside the root, whatever find printed.
    [[ "$d" == "$root/"* ]] || continue
    # Never the current run. Defensive: prune runs before the bundle exists
    # today, but nothing else stops a later caller from pruning mid-run.
    [[ "$d" == "$RUN_BUNDLE_DIR" ]] && continue
    [[ -f "$d/run-manifest.json" ]] || continue
    # Only what this lib wrote: its bundle_dir IS this dir. The file name
    # proves nothing (every runner writes a run-manifest.json into every
    # staging dir), and neither does a suffix: a staging manifest carries its
    # bundle's bundle_dir, which ends in the staging dir's own <x>/<run>.
    jq -e --arg d "$d" '.bundle_dir == $d' "$d/run-manifest.json" >/dev/null 2>&1 || continue
    if rm -rf "$d"; then
      n=$((n + 1))
    else
      echo "run-bundle: WARNING — could not remove the expired bundle $d" >&2
    fi
  done <"$listf"
  rm -f "$listf"
  [[ "$n" -eq 0 ]] || echo "run-bundle: pruned $n bundle(s) older than $keep day(s) under $root"
  return 0
}

# run_bundle_arm <staging> <subpath> [<envelope-json>] — prune, create the
# bundle dir and arm the EXIT handler. <envelope-json> is the runner's own
# manifest envelope (adapter/scenario or scenario/cross_adapter), used only if
# the run ends without writing a verdict. Returns 1 when no bundle dir can be
# created: a run that could leave no evidence is refused before it spends
# anything, which is the whole point of this file.
run_bundle_arm() {
  local staging="$1" sub="$2" envelope="${3:-}" root
  [[ -n "$envelope" ]] || envelope="{}"
  case "$sub" in
    "" | /* | *..*) echo "run-bundle: refusing bundle subpath '$sub'" >&2; return 1 ;;
    *) ;; # a relative path that stays below the root
  esac
  root="$(run_bundle_root)"
  RUN_BUNDLE_STAGING="$staging"
  RUN_BUNDLE_DIR="${root%/}/$sub"
  RUN_BUNDLE_ID="$(run_bundle_new_id)"
  RUN_BUNDLE_STARTED_AT="$(run_bundle_now)"
  RUN_BUNDLE_ENVELOPE="$envelope"
  run_bundle_prune "$root" || true   # loud on its own; housekeeping never blocks a run
  # run-cell.sh names staging by the second, so a second run of the same cell in
  # the same second would share this path, and its evidence would be copied over
  # the first run's. Refuse rather than mix two runs in one bundle.
  if [[ -e "$RUN_BUNDLE_DIR" ]]; then
    echo "run-bundle: a run bundle already exists at $RUN_BUNDLE_DIR (two runs of this cell in the same second?) — refusing to mix two runs; retry" >&2
    return 1
  fi
  if ! (umask 077 && mkdir -p "$RUN_BUNDLE_DIR"); then   # a fresh leaf (above), so 700
    echo "run-bundle: cannot create the run bundle at $RUN_BUNDLE_DIR — refusing to run a cell that would leave no evidence" >&2
    echo "            set IRRLICHT_ONBOARD_RUNS_DIR to a writable directory" >&2
    return 1
  fi
  # shellcheck disable=SC2034  # read by the sourced spawn-record-daemon.sh
  RECORD_DAEMON_EXIT_HANDLER=run_bundle_on_exit
  trap run_bundle_on_exit EXIT
  # A dead stdout ends the run through the handler (WHICH EXITS, header).
  trap 'RUN_BUNDLE_STDOUT_GONE=1; exit 141' PIPE
  # failed_at's line source (FAILED_AT, header). A DEBUG trap the runner set is
  # left alone; top-level endings then get no line. This function carries the
  # trace attribute (declare -ft, below it) for exactly this check: without it
  # bash shows a function no DEBUG trap at all, so `trap -p DEBUG` read empty,
  # no warning printed and debug was picked anyway. 5.3.20 then replaced the
  # runner's trap with the recorder; 3.2.57 put the runner's back when the
  # function returned, so no recorder ran (review of the rework, reproduced on
  # both). With the attribute, the recorder set here when there was no trap
  # outlives the function on both (run-bundle_test.sh's probe section).
  RUN_BUNDLE_LINE_MODE="$(_run_bundle_probe_line_mode)"
  if [[ "$RUN_BUNDLE_LINE_MODE" == debug ]]; then
    if [[ -z "$(trap -p DEBUG)" ]]; then
      # shellcheck disable=SC2064  # the variable IS the trap text, single-quoted where it is set
      trap "$RUN_BUNDLE_DEBUG_TRAP" DEBUG
    else
      echo "run-bundle: WARNING — a DEBUG trap is already set; failed_at will name no line for a top-level exit" >&2
      RUN_BUNDLE_LINE_MODE=none
    fi
  fi
  echo "run bundle: $RUN_BUNDLE_DIR"
}
declare -ft run_bundle_arm

# _run_bundle_probe_line_mode — which failed_at source this bash supports for a
# top-level ending: lineno, debug or none (FAILED_AT, header). It runs $BASH,
# the very binary running the runner, on a five-line script whose exit is on
# line 5, so a bash that reports the line some other way picks the next source
# or none, never a wrong line.
_run_bundle_probe_line_mode() {
  local f out
  f="$(mktemp -t irr-bundle-probe.XXXXXX)" || { echo none; return 0; }
  printf '%s\n' \
    'p() { if [[ "$1" == lineno ]]; then echo "at=${BASH_LINENO[0]}"; else echo "at=$_RUN_BUNDLE_AT_PREV_LINE"; fi; }' \
    'trap '\''p "$M"'\'' EXIT' \
    'M="$1"' \
    '[[ "$M" == lineno ]] || { trap "$RB_PROBE_TRAP" DEBUG; true | false | true; echo "ps=${PIPESTATUS[*]}"; }' \
    'exit 0' > "$f"
  out="$("$BASH" "$f" lineno 2>/dev/null)"
  if [[ "$out" == "at=5" ]]; then
    echo lineno
  else
    out="$(RB_PROBE_TRAP="$RUN_BUNDLE_DEBUG_TRAP" "$BASH" "$f" debug 2>/dev/null | tr '\n' ' ')"
    if [[ "$out" == "ps=0 1 0 at=5 " ]]; then echo debug; else echo none; fi
  fi
  rm -f "$f"
}

# run_bundle_add_teardown <function> — run <function> in the handler before the
# daemon teardown, last added first. Refuses (1) unless this lib's handler owns
# the EXIT trap: a teardown registered with nothing to run it would leak what it
# was meant to stop, so a caller treats the refusal as fatal.
run_bundle_add_teardown() {
  local armed
  armed="$(trap -p EXIT)"
  if [[ "$armed" != "trap -- 'run_bundle_on_exit' EXIT" ]]; then
    echo "run-bundle: cannot register teardown '$1' — the EXIT trap is [$armed], not run_bundle_on_exit (call run_bundle_arm first)" >&2
    return 1
  fi
  RUN_BUNDLE_PRE_TEARDOWNS+=("$1")
}

# run_bundle_track_cli <adapter> <precheck.json> — read this adapter's CLI
# version at both ends of the run (see the header).
run_bundle_track_cli() {
  RUN_BUNDLE_CLI+=("$1"$'\t'"$2")
}

_run_bundle_cli_end() {   # <adapter> <start-value> <cli_bin> <ver_field>
  local adapter="$1" start="$2" bin="$3" field="$4" v
  # Nothing was measured at the start, so nothing is run at the end: this is
  # how Desktop Local (cli_version "", ver_field "") never executes an app.
  [[ "$start" != "unknown" ]] || { echo unknown; return 0; }
  if [[ -z "$bin" || ! "$field" =~ ^[0-9]+$ ]]; then
    echo "run-bundle: WARNING — precheck.json for $adapter names no runnable version arm; agent CLI version at exit is unknown" >&2
    echo unknown
    return 0
  fi
  if v="$(resolve_cli_version "$adapter" "$bin" "$field")" && [[ -n "$v" ]]; then
    printf '%s\n' "$v"
  else
    echo "run-bundle: WARNING — could not re-read the $adapter CLI version at exit; recording it as unknown" >&2
    echo unknown
  fi
  return 0
}

# _run_bundle_cli_json — the version fields as one JSON object (see the header).
# One "<adapter> TAB <start> TAB <end>" row per tracked CLI, shaped by one jq.
# precheck.json's three fields are read in one jq call, joined on US (0x1f):
# a non-whitespace IFS keeps an empty field empty, where a tab would collapse it.
_run_bundle_cli_json() {
  local row adapter pre s bin field rows=""
  for row in ${RUN_BUNDLE_CLI[@]+"${RUN_BUNDLE_CLI[@]}"}; do
    adapter="${row%%$'\t'*}"; pre="${row#*$'\t'}"
    s="" bin="" field=""
    IFS=$'\x1f' read -r s bin field < <(jq -r \
      '[.cli_version // "", .cli_bin // "", .ver_field // ""] | map(tostring) | join("\u001f")' "$pre" 2>/dev/null) || true   # no precheck.json: all three stay empty
    [[ -n "$s" ]] || s=unknown
    rows+="$adapter"$'\t'"$s"$'\t'"$(_run_bundle_cli_end "$adapter" "$s" "$bin" "$field")"$'\n'
  done
  jq -Rnc '[inputs | select(. != "") | split("\t")] |
    if length == 0 then {}
    elif length == 1 then {agent_cli_version_start: .[0][1], agent_cli_version_end: .[0][2]}
    else {agent_cli_versions_start: (map({(.[0]): .[1]}) | add),
          agent_cli_versions_end: (map({(.[0]): .[2]}) | add)} end' <<<"$rows"
}

# run_bundle_write_error_manifest <code> [<extras-json>] — the verdict for a run
# that ended without one. Named *_write_error_manifest so classify-failure_test's
# tripwire reads its code literal the way it reads the two rigs' own
# write_error_manifest calls: the code needs an arm in classify-failure.sh.
#
# The driver's exit reason follows each rig's own manifest: run-cell.sh's one
# driver writes <staging>/driver.exit-reason (driver_exit_reason);
# run-cell-multi.sh's envelope names its adapters in cross_adapter, and each
# driver writes <staging>/<adapter>/driver.exit-reason (driver_exit_reasons).
run_bundle_write_error_manifest() {
  local code="$1" extras="${2:-}" reasons a
  [[ -n "$extras" ]] || extras="{}"
  if jq -e '.cross_adapter | type == "array"' <<<"$RUN_BUNDLE_ENVELOPE" >/dev/null 2>&1; then
    reasons="{}"
    while IFS= read -r a; do
      [[ -n "$a" ]] || continue
      reasons="$(jq -c --arg k "$a" --arg v "$(cat "$RUN_BUNDLE_STAGING/$a/driver.exit-reason" 2>/dev/null || echo missing)" \
        '. + {($k): $v}' <<<"$reasons")"
    done < <(jq -r '.cross_adapter[]' <<<"$RUN_BUNDLE_ENVELOPE")
    reasons="$(jq -c '{driver_exit_reasons: .}' <<<"$reasons")"
  else
    reasons="$(jq -nc --arg r "$(cat "$RUN_BUNDLE_STAGING/driver.exit-reason" 2>/dev/null || echo missing)" \
      '{driver_exit_reason: $r}')"
  fi
  jq -n \
    --argjson envelope "$RUN_BUNDLE_ENVELOPE" \
    --arg error "$code" \
    --arg staging "$RUN_BUNDLE_STAGING" \
    --arg daemon_shutdown "$(cat "$RUN_BUNDLE_STAGING/daemon.shutdown" 2>/dev/null || echo unknown)" \
    --argjson reasons "$reasons" \
    --argjson extras "$extras" \
    '$envelope + {verdict: "ERROR", error: $error} + $reasons
               + {daemon_shutdown: $daemon_shutdown, staging: $staging} + $extras' \
    > "$RUN_BUNDLE_STAGING/run-manifest.json"
}

# _run_bundle_excluded <path> <name> <depth> <parent-name> — the left-out set
# (see the header). The agent homes sit at exactly the two places the runners put
# them: run-cell.sh's agent_home_isolate "$ADAPTER" "$STAGING/$ADAPTER-home"
# (depth 1) and run-cell-multi.sh's "$STAGING/$a/$a-home" (depth 2). A
# directory an agent happens to name *-home deeper down is evidence and is kept.
_run_bundle_excluded() {
  local path="$1" name="$2" depth="$3" parent="$4"
  if [[ "$depth" -eq 1 ]]; then
    [[ "$name" == "mock-server" ]] && return 0
    [[ -d "$path" && ! -L "$path" ]] || return 1
    [[ "$name" == "managed-file-backup" || "$name" == *-home ]] && return 0
    return 1
  fi
  [[ "$depth" -eq 2 && -d "$path" && ! -L "$path" && "$name" == "$parent-home" ]]
}

# _run_bundle_copy_tree <src> <dst> <depth> <rel> — copy, skipping the excluded
# set, and record each skipped path in RUN_BUNDLE_EXCLUDED.
_run_bundle_copy_tree() {
  local src="$1" dst="$2" depth="$3" rel="$4" e name r rc=0
  mkdir -p "$dst" || return 1
  for e in "$src"/* "$src"/.[!.]* "$src"/..?*; do
    [[ -e "$e" || -L "$e" ]] || continue
    name="${e##*/}"
    r="${rel:+$rel/}$name"
    if _run_bundle_excluded "$e" "$name" "$((depth + 1))" "${rel##*/}"; then
      RUN_BUNDLE_EXCLUDED+=("$r")
      continue
    fi
    if [[ -d "$e" && ! -L "$e" && "$depth" -eq 0 ]]; then
      _run_bundle_copy_tree "$e" "$dst/$name" 1 "$r" || rc=1
    else
      cp -pR "$e" "$dst/" || rc=1
    fi
  done
  return "$rc"
}

# _run_bundle_has_verdict — 0 when staging holds a run-manifest.json that
# parses as an object (the runner wrote its own verdict).
_run_bundle_has_verdict() {
  local m="$RUN_BUNDLE_STAGING/run-manifest.json"
  [[ -s "$m" ]] && jq -e 'type == "object"' "$m" >/dev/null 2>&1
}

# _run_bundle_line_has <file> <line> <needle> — 0 when <line> is a line number
# of <file> whose text holds <needle>, whitespace ignored: BASH_COMMAND reprints
# a command with its own spacing.
_run_bundle_line_has() {
  local t n="${3//[[:space:]]/}"
  [[ "$2" =~ ^[1-9][0-9]*$ && -n "$n" ]] || return 1
  t="$(sed -n "${2}p" "$1" 2>/dev/null)"
  t="${t//[[:space:]]/}"
  [[ "$t" == *"$n"* ]]
}

# _run_bundle_failed_at <mode> <frames> <command> <trap-line> <ring-line>
#   <ring-command> <call-line> <call-fn> <file> <stdout-gone> — failed_at as one
# JSON object (FAILED_AT, header). Pure: its inputs are what run_bundle_on_exit
# captured in its first statement, so a test can hand it any combination.
# <frames> is the handler's ${#FUNCNAME[@]}: 2 for a top-level ending (the
# handler and main), more for one inside a function.
_run_bundle_failed_at() {
  local mode="$1" frames="$2" cmd="$3" trap_line="$4" ring_line="$5" ring_cmd="$6" \
    call_line="$7" call_fn="$8" file="$9" gone="${10}" line="" kind=unknown src=none text=""
  if [[ "$gone" == 1 ]]; then
    :   # the dead write's line is not recoverable (header)
  elif [[ "$frames" -gt 2 ]]; then
    src=call_stack
    if _run_bundle_line_has "$file" "$call_line" "$call_fn"; then line="$call_line"; kind=enclosing; fi
  elif [[ "$mode" == lineno ]]; then
    src=bash_lineno
    if _run_bundle_line_has "$file" "$trap_line" "$cmd"; then
      line="$trap_line"; kind=enclosing
      [[ "$cmd" =~ ^exit([[:space:]]|$) ]] && kind="exit"
    fi
  elif [[ "$mode" == debug ]]; then
    src=debug_trap
    if [[ "$ring_cmd" == "$cmd" ]] && _run_bundle_line_has "$file" "$ring_line" "$cmd"; then
      line="$ring_line"; kind=enclosing
      [[ "$cmd" =~ ^exit([[:space:]]|$) ]] && kind="exit"
    fi
  fi
  [[ -z "$line" ]] || text="$(sed -n "${line}p" "$file" 2>/dev/null | sed 's/^[[:space:]]*//')"
  jq -nc --arg file "${file##*/}" --arg line "$line" --arg command "$cmd" --arg text "$text" \
    --arg line_kind "$kind" --arg line_source "$src" \
    '{file: $file, line: (if $line == "" then null else ($line | tonumber) end), command: $command,
      text: $text, line_kind: $line_kind, line_source: $line_source}'
}

# run_bundle_finalize <status-seen> <exit-status> <failed-at-json> — steps 3
# and 4. <status-seen> is the $? the EXIT trap saw; <exit-status> is what the
# handler hands back (run_bundle_on_exit decides it), stamped as exit_code;
# <failed-at-json> is _run_bundle_failed_at's answer, used only when the run
# wrote no verdict.
run_bundle_finalize() {
  local rc="$1" final="$2" failed_at="${3:-}" m detail stamp excluded
  if [[ -z "$RUN_BUNDLE_STAGING" || ! -d "$RUN_BUNDLE_STAGING" ]]; then
    echo "run-bundle: WARNING — the staging dir '$RUN_BUNDLE_STAGING' is gone; there is nothing to bundle" >&2
    return 0
  fi
  m="$RUN_BUNDLE_STAGING/run-manifest.json"

  if ! _run_bundle_has_verdict; then
    # A manifest that does not parse is not a verdict: keep it aside, write one.
    if [[ -s "$m" ]]; then
      mv -f "$m" "$m.unparseable"
      echo "run-bundle: WARNING — run-manifest.json did not parse; kept as run-manifest.json.unparseable" >&2
    fi
    jq -e 'type == "object"' <<<"$failed_at" >/dev/null 2>&1 || failed_at='{"line": null, "line_kind": "unknown"}'
    detail="the runner exited with status $rc without writing a verdict"
    if [[ "$RUN_BUNDLE_STDOUT_GONE" == 1 ]]; then
      detail="the runner's stdout reader went away (e.g. \`run-cell.sh … | head\`): its next write raised SIGPIPE and its PIPE trap ended the run with status $rc; the line of that write is not recoverable"
    elif [[ "$rc" -eq 0 ]]; then
      detail="the EXIT trap saw status 0 with no verdict, which is what bash reports for a fatal signal (TERM, HUP on 3.2.57 and 5.3.20, INT on 5.3.20; bash re-raises it after this handler, so the process really exits 128+N) and, on 3.2, for a set -u/-e expansion abort (an unbound variable, \${x:?}, an empty array) — exit_code reads $final"
    fi
    run_bundle_write_error_manifest "exited_without_verdict" \
      "$(jq -nc --argjson f "$failed_at" --arg d "$detail" '{failed_at: $f, error_detail: $d}')" ||
      echo "run-bundle: WARNING — could not write the fallback run-manifest.json" >&2
  fi

  RUN_BUNDLE_EXCLUDED=()
  if ! _run_bundle_copy_tree "$RUN_BUNDLE_STAGING" "$RUN_BUNDLE_DIR" 0 ""; then
    echo "run-bundle: WARNING — copying $RUN_BUNDLE_STAGING to $RUN_BUNDLE_DIR FAILED; the bundle is incomplete and the full evidence is only in staging" >&2
  fi

  excluded="$(printf '%s\n' ${RUN_BUNDLE_EXCLUDED[@]+"${RUN_BUNDLE_EXCLUDED[@]}"} | jq -R . | jq -sc 'map(select(. != ""))')"
  stamp="$(jq -nc \
    --arg run_id "$RUN_BUNDLE_ID" \
    --arg started_at "$RUN_BUNDLE_STARTED_AT" \
    --arg ended_at "$(run_bundle_now)" \
    --argjson exit_code "$final" \
    --arg bundle_dir "$RUN_BUNDLE_DIR" \
    --argjson bundle_excluded "$excluded" \
    --argjson cli "$(_run_bundle_cli_json)" \
    '{run_id: $run_id, started_at: $started_at, ended_at: $ended_at, exit_code: $exit_code,
      bundle_dir: $bundle_dir, bundle_excluded: $bundle_excluded} + $cli')"
  if jq --argjson stamp "$stamp" '. + $stamp' "$m" > "$m.stamp" 2>/dev/null && mv -f "$m.stamp" "$m"; then
    cp -p "$m" "$RUN_BUNDLE_DIR/run-manifest.json" ||
      echo "run-bundle: WARNING — could not copy the stamped run-manifest.json into $RUN_BUNDLE_DIR" >&2
  else
    rm -f "$m.stamp"
    echo "run-bundle: WARNING — could not stamp run-manifest.json with the run's id, times and versions" >&2
  fi
  chmod 700 "$RUN_BUNDLE_DIR" 2>/dev/null || true
  echo "run bundle: $RUN_BUNDLE_DIR (verdict $(jq -r '.verdict // "?"' "$m" 2>/dev/null))" >&2
  return 0
}

# run_bundle_on_exit — THE EXIT trap of a runner that called run_bundle_arm.
# It captures the exit status and where the run ended FIRST ($BASH_COMMAND, the
# DEBUG record, the call stack; FAILED_AT in the header). The DEBUG record does
# not run inside it: bash runs no DEBUG trap inside a function without the
# trace attribute (measured on 3.2.57 and 5.3.20; a `trap - DEBUG` here was a
# no-op bash undid on return). Then it turns errexit off so a failing teardown can never skip the copy:
# under `set -e` a non-zero return inside an EXIT trap aborts the rest of the
# trap and becomes the exit status (measured: `trap 'a; b' EXIT` with `a`
# returning 3 never ran b and exited 3).
#
# A runner whose stdout reader has gone (`run-cell.sh … | head`, a Ctrl-C'd
# `| tee`) is the next hazard: bash 3.2 keeps the bytes a failed stdout write
# could not deliver in its buffer, and every later $(…) in this handler
# inherits and flushes them into its capture, which corrupts every value the
# manifest is built from (review of #2223, reproduced). So the handler ignores
# SIGPIPE and sends its own stdout, teardown messages included, to
# exit-handler.log in staging; its first line flushes the stale buffer there.
# Its stderr is untouched: the closing "run bundle: <dir>" line stays visible.
#
# The status it hands back (stamped as exit_code): the run's own, except where
# the EXIT trap saw 0 but the run did not succeed. A teardown that failed hands
# back the teardown's status (as under the old `trap stop_record_daemon EXIT`
# with set -e). A run that wrote no verdict hands back 1: after staging every
# success path writes one, and bash hands an EXIT trap $? = 0 for a fatal
# signal and (3.2) for a set -u/-e expansion abort, so 0 there would read as
# success (review of #2223). For a fatal signal that 1 (or the 0 of a run whose
# verdict was already written) is NOT the process's status: bash re-raises the
# signal once this handler returns, so the process exits 128+N — 143 for TERM,
# 129 for HUP, 130 for INT (measured on 3.2.57 and 5.3.20; run-bundle_test.sh's
# signal section). No verdict-less run exits 0 either way.
run_bundle_on_exit() {
  local rc=$? cmd="${BASH_COMMAND:-}" frames="${#FUNCNAME[@]}" trap_line="${BASH_LINENO[0]:-}" \
    ring_line="$_RUN_BUNDLE_AT_PREV_LINE" ring_cmd="$_RUN_BUNDLE_AT_PREV_CMD"
  local failed_at call_line="" call_fn="" file="${BASH_SOURCE[${#BASH_SOURCE[@]}-1]:-}"
  if [[ "$frames" -gt 2 ]]; then
    call_line="${BASH_LINENO[frames-2]:-}"
    call_fn="${FUNCNAME[frames-2]:-}"
  fi
  set +eu
  trap '' PIPE
  if [[ -n "$RUN_BUNDLE_STAGING" && -d "$RUN_BUNDLE_STAGING" ]]; then
    exec >>"$RUN_BUNDLE_STAGING/exit-handler.log"
    # A real write, not an empty one: bash skips an empty printf, which then
    # leaves the stale buffer to the next capture (measured: it did).
    echo "run-bundle: exit handler started (the EXIT trap saw status $rc; command: $cmd)"
  fi
  # Only now, after the stale buffer went to the log: a capture before it would
  # have flushed those bytes into failed_at.
  failed_at="$(_run_bundle_failed_at "$RUN_BUNDLE_LINE_MODE" "$frames" "$cmd" "$trap_line" "$ring_line" \
    "$ring_cmd" "$call_line" "$call_fn" "$file" "$RUN_BUNDLE_STDOUT_GONE")"
  local teardown_rc=0 final i
  for (( i = ${#RUN_BUNDLE_PRE_TEARDOWNS[@]} - 1; i >= 0; i-- )); do
    "${RUN_BUNDLE_PRE_TEARDOWNS[$i]}" || teardown_rc=$?
  done
  if [[ "${RECORD_DAEMON_TRAP_ARMED:-0}" == "1" ]]; then
    stop_record_daemon || teardown_rc=$?
  fi
  final="$rc"
  if [[ "$rc" -eq 0 ]]; then
    if [[ "$teardown_rc" -ne 0 ]]; then
      final="$teardown_rc"
    elif ! _run_bundle_has_verdict; then
      final=1
    fi
  fi
  run_bundle_finalize "$rc" "$final" "$failed_at"
  if [[ "$final" != "$rc" ]]; then
    exit "$final"
  fi
  return 0
}
