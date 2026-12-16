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
#   1. RUN_BUNDLE_PRE_TEARDOWN, when a runner composed one (run-cell.sh's mock).
#   2. stop_record_daemon, if the daemon lib still has it armed — so daemon.log
#      and daemon.shutdown are final and the user's agent config is restored
#      BEFORE anything is copied. Never twice: the explicit stop disarms it.
#   3. A verdict. If the run wrote no run-manifest.json, write one with
#      verdict ERROR, error exited_without_verdict, and failed_at = the file,
#      line, command and source text of the command that exited. Keyed on the
#      missing manifest, never on the exit status: a fatal signal reaches an
#      EXIT trap with $? = 0 (measured on bash 3.2.57: SIGTERM and SIGHUP during
#      a `sleep`, the handler saw 0), so a non-zero test would miss it.
#   4. Copy staging into the bundle, then stamp the manifest (below) and copy
#      the stamped manifest in. A failed copy is a loud warning; it never
#      changes the exit status and never blocks step 2.
#
# MANIFEST FIELDS it stamps onto whatever verdict the run wrote, in staging and
# in the bundle: run_id, started_at, ended_at (ISO-8601 UTC), exit_code (the
# status the handler saw — see step 3 for the signal caveat), bundle_dir,
# bundle_excluded, and the agent CLI version read at both ends of the run. One
# tracked CLI (run-cell.sh) gives agent_cli_version_start / _end as strings;
# several (run-cell-multi.sh) give agent_cli_versions_start / _end as objects
# keyed by adapter — the driver_exit_reason / driver_exit_reasons precedent.
# The start value is precheck.json's cli_version. The end value is RE-READ at
# exit through resolve_cli_version with precheck's own cli_bin and ver_field
# (copilot moved 1.0.77 → 1.0.78 mid-sweep in #1333). A version that cannot be
# read is "unknown", never the other end's value; a run whose precheck measured
# none (Desktop Local, where cli_bin is Claude.app) executes nothing at exit.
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
# (default 30), using a numeric -mtime: this host's find is bfs, which rejects
# relative dates. Only directories at exactly <root>/<x>/<run> that hold a
# run-manifest.json are removed. A KEEP_DAYS that is not a whole number, or a
# find that fails, is reported loudly and prunes nothing.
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
# A function the handler runs before the daemon teardown. run-cell.sh sets it to
# stop_recipe_mock when it launches a mock (start_recipe_mock).
RUN_BUNDLE_PRE_TEARDOWN=""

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
  local root="$1" keep="${IRRLICHT_ONBOARD_RUNS_KEEP_DAYS-30}" errf found rc d n=0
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
    [[ "$d" == "$RUN_BUNDLE_DIR" ]] && continue        # never the current run
    [[ -f "$d/run-manifest.json" ]] || continue         # only what this lib wrote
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
  if ! (umask 077 && mkdir -p "$RUN_BUNDLE_DIR") || ! chmod 700 "$RUN_BUNDLE_DIR"; then
    echo "run-bundle: cannot create the run bundle at $RUN_BUNDLE_DIR — refusing to run a cell that would leave no evidence" >&2
    echo "            set IRRLICHT_ONBOARD_RUNS_DIR to a writable directory" >&2
    return 1
  fi
  # shellcheck disable=SC2034  # read by the sourced spawn-record-daemon.sh
  RECORD_DAEMON_EXIT_HANDLER=run_bundle_on_exit
  trap run_bundle_on_exit EXIT
  echo "run bundle: $RUN_BUNDLE_DIR"
}

# run_bundle_track_cli <adapter> <precheck.json> — read this adapter's CLI
# version at both ends of the run (see the header).
run_bundle_track_cli() {
  RUN_BUNDLE_CLI+=("$1"$'\t'"$2")
}

_run_bundle_cli_start() {
  local v
  v="$(jq -r '.cli_version // empty' "$1" 2>/dev/null)"
  printf '%s\n' "${v:-unknown}"
}

_run_bundle_cli_end() {   # <adapter> <precheck.json> <start-value>
  local adapter="$1" pre="$2" start="$3" bin field v
  # Nothing was measured at the start, so nothing is run at the end: this is
  # how Desktop Local (cli_bin Claude.app, cli_version "") never executes an app.
  [[ "$start" != "unknown" ]] || { echo unknown; return 0; }
  bin="$(jq -r '.cli_bin // empty' "$pre" 2>/dev/null)"
  field="$(jq -r '.ver_field // empty' "$pre" 2>/dev/null)"
  if [[ -z "$bin" || ! "$field" =~ ^[0-9]+$ || "$bin" == "Claude.app" ]]; then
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
_run_bundle_cli_json() {
  local n="${#RUN_BUNDLE_CLI[@]}" row adapter pre s e starts="{}" ends="{}"
  [[ "$n" -gt 0 ]] || { echo "{}"; return 0; }
  for row in "${RUN_BUNDLE_CLI[@]}"; do
    adapter="${row%%$'\t'*}"; pre="${row#*$'\t'}"
    s="$(_run_bundle_cli_start "$pre")"
    e="$(_run_bundle_cli_end "$adapter" "$pre" "$s")"
    starts="$(jq -c --arg k "$adapter" --arg v "$s" '. + {($k): $v}' <<<"$starts")"
    ends="$(jq -c --arg k "$adapter" --arg v "$e" '. + {($k): $v}' <<<"$ends")"
  done
  if [[ "$n" -eq 1 ]]; then
    jq -nc --arg s "$s" --arg e "$e" '{agent_cli_version_start: $s, agent_cli_version_end: $e}'
  else
    jq -nc --argjson s "$starts" --argjson e "$ends" '{agent_cli_versions_start: $s, agent_cli_versions_end: $e}'
  fi
}

# run_bundle_write_error_manifest <code> [<extras-json>] — the verdict for a run
# that ended without one. Named *_write_error_manifest so classify-failure_test's
# tripwire reads its code literal the way it reads the two rigs' own
# write_error_manifest calls: the code needs an arm in classify-failure.sh.
run_bundle_write_error_manifest() {
  local code="$1" extras="${2:-}" reason
  [[ -n "$extras" ]] || extras="{}"
  reason="$(cat "$RUN_BUNDLE_STAGING/driver.exit-reason" 2>/dev/null || echo missing)"
  jq -n \
    --argjson envelope "$RUN_BUNDLE_ENVELOPE" \
    --arg error "$code" \
    --arg staging "$RUN_BUNDLE_STAGING" \
    --arg daemon_shutdown "$(cat "$RUN_BUNDLE_STAGING/daemon.shutdown" 2>/dev/null || echo unknown)" \
    --arg driver_exit_reason "$reason" \
    --argjson extras "$extras" \
    '$envelope + {verdict: "ERROR", error: $error, driver_exit_reason: $driver_exit_reason,
                  daemon_shutdown: $daemon_shutdown, staging: $staging} + $extras' \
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

# run_bundle_finalize <exit-status> <line> <file> <command> — steps 3 and 4.
run_bundle_finalize() {
  local rc="$1" line="$2" file="$3" cmd="$4" m text failed_at detail stamp excluded
  if [[ -z "$RUN_BUNDLE_STAGING" || ! -d "$RUN_BUNDLE_STAGING" ]]; then
    echo "run-bundle: WARNING — the staging dir '$RUN_BUNDLE_STAGING' is gone; there is nothing to bundle" >&2
    return 0
  fi
  m="$RUN_BUNDLE_STAGING/run-manifest.json"

  # A manifest that does not parse is not a verdict: keep it aside, write one.
  if [[ -s "$m" ]] && ! jq -e 'type == "object"' "$m" >/dev/null 2>&1; then
    mv -f "$m" "$m.unparseable"
    echo "run-bundle: WARNING — run-manifest.json did not parse; kept as run-manifest.json.unparseable" >&2
  fi
  if [[ ! -s "$m" ]]; then
    [[ "$line" =~ ^[0-9]+$ ]] || line=0
    text="$(sed -n "${line}p" "$file" 2>/dev/null | sed 's/^[[:space:]]*//')"
    failed_at="$(jq -nc --arg file "${file##*/}" --argjson line "$line" --arg command "$cmd" --arg text "$text" \
      '{file: $file, line: $line, command: $command, text: $text}')"
    detail="the runner exited with status $rc without writing a verdict"
    if [[ "$rc" -eq 0 ]]; then
      detail="no verdict and exit status 0 — the runner was most likely killed by a signal (an EXIT trap run by a fatal signal sees \$? = 0)"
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
    --argjson exit_code "$rc" \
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
# It captures the exit status and the exiting command FIRST (inside this
# function BASH_LINENO[0] / BASH_SOURCE[1] name the command that exited, also
# when it was inside a sourced lib's function — measured on bash 3.2.57), then
# turns errexit off so a failing teardown can never skip the copy: under `set -e`
# a non-zero return inside an EXIT trap aborts the rest of the trap and becomes
# the exit status (measured: `trap 'a; b' EXIT` with `a` returning 3 never ran b
# and exited 3).
run_bundle_on_exit() {
  local rc=$? line="${BASH_LINENO[0]:-0}" file="${BASH_SOURCE[1]:-}" cmd="${BASH_COMMAND:-}"
  set +eu
  local teardown_rc=0
  if [[ -n "$RUN_BUNDLE_PRE_TEARDOWN" ]]; then
    "$RUN_BUNDLE_PRE_TEARDOWN" || teardown_rc=$?
  fi
  if [[ "${RECORD_DAEMON_TRAP_ARMED:-0}" == "1" ]]; then
    stop_record_daemon || teardown_rc=$?
  fi
  run_bundle_finalize "$rc" "$line" "$file" "$cmd"
  # A teardown that failed on an otherwise clean exit must not read as success
  # (with the old `trap stop_record_daemon EXIT` under set -e it did not either).
  # Every other status is the run's own, and returning keeps it.
  if [[ "$rc" -eq 0 && "$teardown_rc" -ne 0 ]]; then
    exit "$teardown_rc"
  fi
  return 0
}
