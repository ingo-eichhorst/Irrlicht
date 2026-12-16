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
# WHAT THE HANDLER DOES, in this order. The order is the point:
#   1. The teardowns a runner registered with run_bundle_add_teardown, last
#      registered first (run-cell.sh's mock).
#   2. stop_record_daemon, if the daemon lib still has it armed — so daemon.log
#      and daemon.shutdown are final and the user's agent config is restored
#      BEFORE anything is copied. Never twice: the explicit stop disarms it.
#   3. A verdict. If the run wrote no run-manifest.json, write one with
#      verdict ERROR, error exited_without_verdict, and failed_at = the file,
#      line, command and source text of the command that exited. Keyed on the
#      missing manifest, never on the exit status, which cannot tell (see
#      run_bundle_on_exit).
#   4. Copy staging into the bundle, then stamp the manifest (below) and copy
#      the stamped manifest in. A failed copy is a loud warning; it never
#      changes the exit status and never blocks step 2.
#
# MANIFEST FIELDS it stamps onto whatever verdict the run wrote, in staging and
# in the bundle: run_id, started_at, ended_at (ISO-8601 UTC), exit_code (the
# status the runner exits with — see run_bundle_on_exit), bundle_dir,
# bundle_excluded, and the agent CLI version read at both ends of the run. One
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
# Only directories at exactly <root>/<x>/<run> whose run-manifest.json this lib
# stamped (its bundle_dir ends in that <x>/<run>) are removed. A KEEP_DAYS that
# is not a whole number, or a find that fails, is reported loudly and prunes
# nothing.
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

run_bundle_root() {
  printf '%s\n' "${IRRLICHT_ONBOARD_RUNS_DIR:-$HOME/.local/state/irrlicht-onboard/runs}"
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
  local root="$1" keep="${IRRLICHT_ONBOARD_RUNS_KEEP_DAYS-30}" errf found rc d rel n=0
  if [[ ! "$keep" =~ ^[0-9]+$ ]]; then
    echo "run-bundle: IRRLICHT_ONBOARD_RUNS_KEEP_DAYS='$keep' is not a whole number of days — NOT pruning $root" >&2
    return 1
  fi
  [[ -d "$root" ]] || return 0
  errf="$(mktemp -t irr-bundle-prune.XXXXXX)" || {
    echo "run-bundle: WARNING — prune could not create a temp file; nothing was pruned under $root" >&2
    return 1
  }
  found="$(find "$root" -mindepth 2 -maxdepth 2 -type d -mtime "+$keep" 2>"$errf")"
  rc=$?
  if [[ "$rc" -ne 0 ]]; then
    echo "run-bundle: WARNING — prune could not look under $root (find exit $rc: $(head -n1 "$errf")); nothing was pruned" >&2
    rm -f "$errf"
    return 1
  fi
  rm -f "$errf"
  while IFS= read -r d; do
    [[ -n "$d" ]] || continue
    # Never the current run. Defensive: prune runs before the bundle exists
    # today, but nothing else stops a later caller from pruning mid-run.
    [[ "$d" == "$RUN_BUNDLE_DIR" ]] && continue
    [[ -f "$d/run-manifest.json" ]] || continue
    # Only what this lib wrote. The file name proves nothing (every runner
    # writes a run-manifest.json into every staging dir), so the manifest must
    # carry the bundle_dir this lib stamps, ending in this dir's own <x>/<run>.
    # A hand-copied staging dir under a custom root, or a bundle whose stamp
    # failed, is kept.
    rel="/${d%/*}"; rel="/${rel##*/}/${d##*/}"
    jq -e --arg rel "$rel" '(.bundle_dir // "") | type == "string" and endswith($rel)' \
      "$d/run-manifest.json" >/dev/null 2>&1 || continue
    if rm -rf "$d"; then
      n=$((n + 1))
    else
      echo "run-bundle: WARNING — could not remove the expired bundle $d" >&2
    fi
  done <<<"$found"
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
  echo "run bundle: $RUN_BUNDLE_DIR"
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

# run_bundle_finalize <status-seen> <exit-status> <line> <file> <command> —
# steps 3 and 4. <status-seen> is the $? the EXIT trap saw; <exit-status> is
# what the runner exits with (run_bundle_on_exit decides it), and is stamped as
# exit_code.
run_bundle_finalize() {
  local rc="$1" final="$2" line="$3" file="$4" cmd="$5" m text failed_at line_kind detail stamp excluded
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
    [[ "$line" =~ ^[0-9]+$ ]] || line=0
    text="$(sed -n "${line}p" "$file" 2>/dev/null | sed 's/^[[:space:]]*//')"
    # line_kind says how far to trust line/text (measured on bash 3.2.57):
    #   exit      — the run ended on an explicit `exit`: line and text are that
    #               command's, also inside a sourced lib's function;
    #   enclosing — anything else (a set -e/-u abort, a signal): bash reports
    #               the line of the enclosing function definition or compound
    #               statement (`if`/`case`/`for`), so only `command` is exact.
    line_kind=enclosing
    [[ "$cmd" =~ ^exit([[:space:]]|$) ]] && line_kind="exit"
    failed_at="$(jq -nc --arg file "${file##*/}" --argjson line "$line" --arg command "$cmd" --arg text "$text" \
      --arg line_kind "$line_kind" \
      '{file: $file, line: $line, command: $command, text: $text, line_kind: $line_kind}')"
    detail="the runner exited with status $rc without writing a verdict"
    if [[ "$rc" -eq 0 ]]; then
      detail="the EXIT trap saw status 0 with no verdict, which is what bash 3.2 reports for both a fatal signal (TERM, HUP) and a set -u/-e expansion abort (an unbound variable, \${x:?}, an empty array) — reported as exit status $final"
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
# It captures the exit status and the exiting command FIRST (BASH_LINENO[0] /
# BASH_SOURCE[1] / BASH_COMMAND; see finalize's line_kind for how exact the line
# is), then turns errexit off so a failing teardown can never skip the copy:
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
# The status: the run's own, except where the EXIT trap saw 0 but the run did
# not succeed. A teardown that failed exits with the teardown's status (as
# under the old `trap stop_record_daemon EXIT` with set -e). A run that wrote no
# verdict exits 1: after staging every success path writes one, and bash 3.2
# hands an EXIT trap $? = 0 both for a fatal signal and for a set -u/-e
# expansion abort, so 0 there would read as success (review of #2223). The cost
# is that a TERM/HUP death exits 1 instead of 143/129; the manifest's
# error_detail names both causes, and failed_at.command the command that ran.
run_bundle_on_exit() {
  local rc=$? line="${BASH_LINENO[0]:-0}" file="${BASH_SOURCE[1]:-}" cmd="${BASH_COMMAND:-}"
  set +eu
  trap '' PIPE
  if [[ -n "$RUN_BUNDLE_STAGING" && -d "$RUN_BUNDLE_STAGING" ]]; then
    exec >>"$RUN_BUNDLE_STAGING/exit-handler.log"
    # A real write, not an empty one: bash skips an empty printf, which then
    # leaves the stale buffer to the next capture (measured: it did).
    echo "run-bundle: exit handler started (the EXIT trap saw status $rc; command: $cmd)"
  fi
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
  run_bundle_finalize "$rc" "$final" "$line" "$file" "$cmd"
  if [[ "$final" != "$rc" ]]; then
    exit "$final"
  fi
  return 0
}
