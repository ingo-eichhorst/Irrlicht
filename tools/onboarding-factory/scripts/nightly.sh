#!/usr/bin/env bash
# nightly.sh — drive one night of agent re-verification (#2231), over the
# versions installed on this host or over each agent's latest release.
#
# It DRIVES and only records facts. Every verdict — green, yellow, red, NOT RUN,
# and the night's own — is decided by `of nightly report` (cmd/of/nightly.go),
# whose rules are unit-tested; the one decision this script must take mid-night,
# whether an attempt is red and so to be retried, asks the same judge through
# `of nightly grade`, and whether a red cell is due a control run through
# `of nightly control`. Nothing here calls an LLM, schedules itself, notifies
# anyone, writes under replaydata/ or touches a global install:
# nightly-scheduled.sh is what runs on a schedule and tells somebody.
#
# Usage:
#   nightly.sh [--agents a,b] [--cells core|canary|all|<name,name>] [--shared-host]
#              [--versions installed|latest] [--dry-run] [--night-dir <dir>]
#
#   --versions     installed (default): test whatever is on PATH; install
#                  nothing, run no control. latest: test `of release latest`,
#                  installed into its own prefix (VERSIONS, below).
#   --agents       default: every agent column `of status` lists.
#   --cells        core (default): the core-twelve cells observed for the agent
#                  in the cli-local profile; canary: two fixed ones of them;
#                  all: every observed cell; or a comma-separated list of
#                  scenario names (each must be observed).
#   --shared-host  this host's config files are shared with other sessions
#                  (the Factory host): every righome.Unisolatable column is NOT
#                  RUN, because a live cell writes the recording daemon's
#                  hook/plugin config into the real home (claudecode's
#                  ~/.claude/settings.json, opencode's ~/.config/opencode/plugin)
#                  and every other session on the host would then post to it.
#   --dry-run      stop after detection, preflight and selection; print the
#                  census; write nothing durable. With --versions latest it shows
#                  the version that would be tested and the control's, and
#                  installs nothing.
#   --night-dir    default: ${IRRLICHT_ONBOARD_NIGHTS_DIR:-$HOME/.local/state/
#                  irrlicht-onboard/nights}/<UTC timestamp>, the sibling of
#                  run-bundle.sh's runs/ directory.
#
# The night dir holds night.json (ref, host, per-agent detection and
# preflight), cells.jsonl (one line per attempt), runs/ (one run-bundle root per
# attempt), logs/, and — written last — an empty `complete` marker. A night that
# died leaves no marker, and the report reads that as red.
#
# Exit codes: 0 the night ran to its marker (read the verdict with
# `of nightly report <night-dir>`); 2 the night refused to start or aborted — a
# missing tool, a dirty replaydata/agents/, a missing preflight lib, an
# unparsable judge answer. Neither code says anything about the cells.
#
# FROZEN REF. The night runs in one checkout and records `git rev-parse HEAD`;
# run-cell.sh builds irrlichd per cell from that same checkout. At the end it
# records HEAD again and whether `git status --porcelain -- replaydata` is empty;
# the report turns either change red. Preparing the checkout is the caller's job.
#
# COEXIST MODE. The production irrlichd may be running on this host, and
# precheck.sh refuses to start while one is, unless IRRLICHT_ONBOARD_HOME and
# IRRLICHT_ONBOARD_BIND_ADDR are set. The night sets both to values it owns
# (a short /tmp home, because the daemon's unix socket path is capped at 104
# bytes, and the first free port from 7850) unless the caller already set them.
#
# NO CLAUDE HISTORY. The recording daemon reads every agent's transcripts, not
# only those of the agent under test (scopedOutByRecordAdapters in
# core/application/services/permission_service.go narrows hook installs only).
# On the Factory host it worked through the whole of ~/.claude/projects first
# and saw the cell's session late or never (#2233). So every cell but
# claudecode's runs with CLAUDE_CONFIG_DIR at an empty folder in the night dir.
#
# VERSIONS (--versions latest). agent-install.sh installs the version under test
# into its own prefix; the prefix's bin dir goes first on PATH, with every
# KEY=VALUE line of `agent-install.sh --env`, for that agent's preflight and
# cells only. An agent with no recipe, a failed install or a latest version that
# could not be looked up is NOT RUN: the installed version is never used instead.
# The checks that need no install (driver, --shared-host, cell selection) come
# first, so an agent they refuse is never installed. A column whose version is
# read from a store (precheck.sh's "@store" arm: opencode-v2) is NOT RUN, because
# its driver talks to a service that is already running and a prefix cannot
# change what it tests.
#
# A cell that is red on both attempts is run once more on the agent's verified
# version, installed the same way when it is first needed: the CONTROL run. The
# judge decides whether one is due and what it says about the red.
#
# The drivers start the agent with `tmux new-session`. A pane on a server that
# already runs gets the caller's PATH but none of its other variables (measured
# on tmux 3.8a), so the self-update switches would be lost there. A latest night
# therefore points TMUX_TMPDIR at a directory of its own: each cell starts a
# fresh server, which inherits that cell's whole environment. The directory is
# removed at exit unless a session is still alive in it.
#
# HOMES (--versions latest). codex and pi keep their login in their home. When the
# caller chose no home (CODEX_HOME, PI_CODING_AGENT_DIR), each gets one for the
# night under /tmp/irr-homes.*, with the real login linked in
# (lib/agent-night-home.sh). At the end the night records in night.json whether
# the link and the login behind it are still good; if not, the report is red. The
# homes are removed at exit, except one whose link was replaced or whose codex
# server still runs, and all of them stay while a tmux session is still alive.
#
# Test seams (all optional): NIGHTLY_REPO_ROOT, NIGHTLY_OF (the `of` binary),
# NIGHTLY_RUN_CELL, NIGHTLY_AGENT_PREFLIGHT_LIB, NIGHTLY_CELL_TIMEOUT (seconds
# per run-cell attempt, default 1800), NIGHTLY_CLASSIFY_FAILURE,
# NIGHTLY_AGENT_INSTALL, NIGHTLY_HOMES_PARENT (where the agents' homes go, /tmp).
#
# --shared-host makes NOT RUN every column in righome.Unisolatable (read from Go
# with `of nightly unisolatable`, never retyped here: today antigravity,
# claudecode, gemini-cli and opencode 1.x), because a live cell of any of them
# writes the recording daemon's hook or plugin config into the real home that
# every session on the host shares.
#
# HALT. A failure that leaves the host unsafe (managed_file_restore_failed,
# driver_session_leaked, driver_teardown_unverifiable, working_tree_dirty) or a
# timeout (run-cell is TERMed, then KILLed after 30 s, so its EXIT-trap restore is
# not guaranteed) stops ALL further live driving, for every agent. Each cell left
# undriven gets a `halted` line in cells.jsonl and is NOT RUN with the reason;
# the night is red through the triggering cell, and the marker is still written.
# The rule covers control runs both ways: after a halt a control that was due is
# not run, and a control that leaves the host unsafe or times out halts the night.
#
# Bash 3.2 compatible (no associative arrays).

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=lib/cli-version.sh
source "$SCRIPT_DIR/lib/cli-version.sh"
# For agent_install_recipe, the dry-run census's "is there a recipe" question.
# Installs go through the CLI.
# shellcheck source=lib/agent-install.sh
source "$SCRIPT_DIR/lib/agent-install.sh"
# shellcheck source=lib/agent-home.sh
source "$SCRIPT_DIR/lib/agent-home.sh"
# shellcheck source=lib/agent-night-home.sh
source "$SCRIPT_DIR/lib/agent-night-home.sh"

die() { echo "nightly: $*" >&2; exit 2; }
TAB="$(printf '\t')"

AGENTS_ARG=""
CELLS_ARG="core"
SHARED_HOST=0
DRY_RUN=0
NIGHT_DIR_ARG=""
VERSIONS="installed"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --agents)      [[ $# -ge 2 ]] || die "--agents needs a value"; AGENTS_ARG="$2"; shift 2 ;;
    --cells)       [[ $# -ge 2 ]] || die "--cells needs a value"; CELLS_ARG="$2"; shift 2 ;;
    --shared-host) SHARED_HOST=1; shift ;;
    --versions)    [[ $# -ge 2 ]] || die "--versions needs a value"; VERSIONS="$2"; shift 2 ;;
    --dry-run)     DRY_RUN=1; shift ;;
    --night-dir)   [[ $# -ge 2 ]] || die "--night-dir needs a value"; NIGHT_DIR_ARG="$2"; shift 2 ;;
    -h|--help)     sed -n '2,/^set -uo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
    *)             die "unknown argument: $1" ;;
  esac
done

case "$VERSIONS" in installed | latest) ;; *) die "--versions is installed or latest, not '$VERSIONS'" ;; esac

for tool in git jq lsof; do
  command -v "$tool" >/dev/null 2>&1 || die "$tool is required"
done

# A relative night dir is resolved here, before the cd into the checkout below:
# afterwards it would land inside the repo.
abs_path() { case "$1" in /*) printf '%s\n' "$1" ;; *) printf '%s/%s\n' "$PWD" "$1" ;; esac; }
[[ -z "$NIGHT_DIR_ARG" ]] || NIGHT_DIR_ARG="$(abs_path "$NIGHT_DIR_ARG")"
[[ -z "${IRRLICHT_ONBOARD_NIGHTS_DIR:-}" ]] || IRRLICHT_ONBOARD_NIGHTS_DIR="$(abs_path "$IRRLICHT_ONBOARD_NIGHTS_DIR")"

REPO_ROOT="${NIGHTLY_REPO_ROOT:-$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel 2>/dev/null)}"
[[ -n "$REPO_ROOT" && -d "$REPO_ROOT" ]] || die "not in a git repository"
cd "$REPO_ROOT" || die "cannot enter $REPO_ROOT"

RUN_CELL="${NIGHTLY_RUN_CELL:-$SCRIPT_DIR/run-cell.sh}"
CLASSIFY="${NIGHTLY_CLASSIFY_FAILURE:-$SCRIPT_DIR/lib/classify-failure.sh}"
PRECHECK="$SCRIPT_DIR/precheck.sh"
AGENT_INSTALL="${NIGHTLY_AGENT_INSTALL:-$SCRIPT_DIR/agent-install.sh}"
CELL_TIMEOUT="${NIGHTLY_CELL_TIMEOUT:-1800}"
[[ "$CELL_TIMEOUT" =~ ^[0-9]+$ ]] || die "NIGHTLY_CELL_TIMEOUT='$CELL_TIMEOUT' is not a whole number of seconds"

# --- the preflight lib (#2234). Absent is a refusal, never a pass. -----------
PREFLIGHT_LIB="${NIGHTLY_AGENT_PREFLIGHT_LIB:-$SCRIPT_DIR/lib/agent-preflight.sh}"
[[ -f "$PREFLIGHT_LIB" ]] || die "the agent preflight lib is missing ($PREFLIGHT_LIB, from #2234): refusing to run, because a night without per-agent preflight would read a missing probe as a pass"
# shellcheck source=/dev/null
source "$PREFLIGHT_LIB" || die "the agent preflight lib failed to load: $PREFLIGHT_LIB"
declare -F agent_preflight >/dev/null || die "$PREFLIGHT_LIB defines no agent_preflight function"

# --- the `of` binary, from this checkout's ref --------------------------------
OF="${NIGHTLY_OF:-}"
if [[ -z "$OF" ]]; then
  command -v go >/dev/null 2>&1 || die "go is required to build \`of\` (or set NIGHTLY_OF)"
  OF="$REPO_ROOT/.build/nightly/of"
  mkdir -p "$REPO_ROOT/.build/nightly" || die "cannot create $REPO_ROOT/.build/nightly"
  (cd "$REPO_ROOT" && go build -o "$OF" ./tools/onboarding-factory/cmd/of) || die "could not build \`of\`"
fi
[[ -x "$OF" ]] || die "the of binary is not executable: $OF"

# --- night dir and the frozen ref ---------------------------------------------
NIGHT_TS="$(date -u +%Y%m%dT%H%M%SZ)"
STARTED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
HOST="$(hostname -s 2>/dev/null || hostname)"
REF="$(git -C "$REPO_ROOT" rev-parse HEAD)" || die "cannot read HEAD"

# What the night made outside its own dir. Emptied here, so that cleanup never
# removes a directory the caller's environment names.
OWN_HOME=""; OWN_TMUX=""; OWN_HOMES=""
cleanup() {
  local home
  [[ -z "$OWN_HOME" ]] || rm -rf "$OWN_HOME"
  if [[ -n "$OWN_TMUX" ]] && TMUX_TMPDIR="$OWN_TMUX" tmux list-sessions >/dev/null 2>&1; then
    # An agent that still runs may yet refresh its login through its home.
    echo "nightly: a tmux session is still alive; look with: TMUX_TMPDIR=$OWN_TMUX tmux list-sessions${OWN_HOMES:+; the agent homes stay in $OWN_HOMES}" >&2
    return 0
  fi
  [[ -z "$OWN_TMUX" ]] || rm -rf "$OWN_TMUX"
  [[ -n "$OWN_HOMES" ]] || return 0
  for home in "$OWN_HOMES"/*; do
    [[ ! -d "$home" ]] || night_home_remove "${home##*/}" "$home"
  done
  rmdir "$OWN_HOMES" 2>/dev/null
}

if [[ "$DRY_RUN" == 1 ]]; then
  NIGHT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/nightly-dry.XXXXXX")" || die "cannot create a scratch dir"
  trap 'rm -rf "$NIGHT_DIR"' EXIT
else
  trap cleanup EXIT
  NIGHTS_DIR="${IRRLICHT_ONBOARD_NIGHTS_DIR:-$HOME/.local/state/irrlicht-onboard/nights}"
  NIGHT_DIR="${NIGHT_DIR_ARG:-$NIGHTS_DIR/$NIGHT_TS}"
  [[ -e "$NIGHT_DIR" ]] && die "the night dir already exists: $NIGHT_DIR"
  (umask 077 && mkdir -p "$NIGHT_DIR/runs" "$NIGHT_DIR/logs") || die "cannot create $NIGHT_DIR"
  : > "$NIGHT_DIR/cells.jsonl" || die "cannot create cells.jsonl"
  # A dirty fixture tree is refused up front: precheck.sh refuses it per cell
  # anyway, and a night that started on one would grade a tree that is not the ref.
  dirty="$(git -C "$REPO_ROOT" status --porcelain -- replaydata/agents/)" || die "git status failed"
  if [[ -n "$dirty" ]]; then
    rm -rf "$NIGHT_DIR"
    die "replaydata/agents/ has uncommitted changes; a night runs on a clean ref:
$dirty"
  fi
fi
mkdir -p "$NIGHT_DIR/logs" "$NIGHT_DIR/runs" || die "cannot create $NIGHT_DIR/logs"
AGENTS_JSONL="$NIGHT_DIR/agents.jsonl"
: > "$AGENTS_JSONL" || die "cannot create agents.jsonl"

HALT_REASON=""
# write_night_json <ref_end> <replaydata_changed true|false|null> <ended_at>
write_night_json() {
  jq -n \
    --arg night "$NIGHT_TS" --arg host "$HOST" --arg started "$STARTED_AT" \
    --arg ended "$3" --arg ref "$REF" --arg ref_end "$1" --arg versions "$VERSIONS" \
    --argjson changed "$2" --argjson shared "$([[ $SHARED_HOST == 1 ]] && echo true || echo false)" \
    --arg halted "$HALT_REASON" --slurpfile agents "$AGENTS_JSONL" \
    '{schema: 3, versions: $versions, night: $night, host: $host, started_at: $started, ended_at: $ended,
      ref: $ref, ref_end: $ref_end, shared_host: $shared, replaydata_changed: $changed,
      halted: $halted, agents: $agents}' > "$NIGHT_DIR/night.json.tmp" &&
    mv "$NIGHT_DIR/night.json.tmp" "$NIGHT_DIR/night.json"
}

redact_home() {
  local s="$1" tilde='~'
  # Not when HOME is empty or "/": replacing it would shred every path.
  case "${HOME:-}" in "" | /) printf '%s' "$s"; return 0 ;; *) ;; esac  # a home directory to redact
  printf '%s' "${s//"$HOME"/$tilde}"
}

# first_line <text>: the first non-empty line, home paths redacted.
first_line() {
  local line
  line="$(printf '%s\n' "$1" | awk 'NF {print; exit}')"
  redact_home "$line"
}

# --- detection and preflight, one agent ---------------------------------------
# table_arm <agent>: prints "<bin> <field>" from precheck.sh's CLI-version table,
# the one copy of it this script reads (adapter-tables_test.sh keeps it equal to
# promote-recording.sh's). Exit 1 when the table has no arm for the agent.
table_arm() {
  local line
  line="$(grep -E "^[[:space:]]*$1\)[[:space:]]*CLI_BIN=\"[^\"]*\";[[:space:]]*VER_FIELD=[0-9]+" "$PRECHECK" | head -n1)"
  [[ -n "$line" ]] || return 1
  printf '%s\n' "$line" | sed -E 's/^[[:space:]]*[^)]*\)[[:space:]]*CLI_BIN="([^"]*)";[[:space:]]*VER_FIELD=([0-9]+).*/\1 \2/'
}

VERIFIED_JSON="$(jq -c '.meta.verified_versions // {}' "$REPO_ROOT/replaydata/agents/scenarios.json" 2>/dev/null)" ||
  die "cannot read meta.verified_versions from replaydata/agents/scenarios.json"

# last_line <text>: the last non-empty line, home paths redacted.
last_line() {
  local line
  line="$(printf '%s\n' "$1" | awk 'NF {l = $0} END {print l}')"
  redact_home "$line"
}

# env_file <agent> <version>: where prepare_version leaves the environment of
# that version's prefix, one KEY=VALUE per line, PATH first.
env_file() { printf '%s\n' "$NIGHT_DIR/logs/env-$1-$2"; }

# load_env <file>: sets RUN_ENV to the file's lines. A missing or empty file
# aborts the night: an empty RUN_ENV would run the installed CLI instead.
RUN_ENV=()
load_env() {
  local kv
  RUN_ENV=()
  [[ -s "$1" ]] || die "no prefix environment at $1"
  while IFS= read -r kv; do RUN_ENV+=("$kv"); done < "$1"
}

# own_home <agent>: sets HOME_LINE to VAR=<dir> for an agent that gets a home for
# the night, making it on the first call; empty for every other agent. Returns 1
# with PV_REASON when the home cannot be made.
own_home() {
  local var why
  HOME_LINE=""
  var="$(night_home_var "$1")" || return 0
  if [[ -z "$OWN_HOMES" ]]; then
    OWN_HOMES="$(mktemp -d "${NIGHTLY_HOMES_PARENT:-/tmp}/irr-homes.XXXXXX")" || die "cannot create a directory for the agents' homes"
  fi
  if [[ ! -d "$OWN_HOMES/$1" ]] && ! why="$(night_home_create "$1" "$OWN_HOMES/$1")"; then
    PV_REASON="no home for the night: $why"
    return 1
  fi
  HOME_LINE="$var=$OWN_HOMES/$1"
}

# prepare_version <agent> <version>: installs the version into its own prefix (or
# reuses it) and writes env_file. Returns 1 with PV_REASON when the agent cannot
# run on that version; there is no other version to fall back to.
prepare_version() {
  local agent="$1" version="$2" errf bindir rc lines kv envf
  PV_REASON=""
  errf="$NIGHT_DIR/logs/install-$agent-$version.err"
  envf="$(env_file "$agent" "$version")"
  bindir="$(bash "$AGENT_INSTALL" "$agent" "$version" 2>"$errf" </dev/null)"; rc=$?
  case "$rc" in
    0) ;;
    3) PV_REASON="no install recipe: $(last_line "$(cat "$errf")")"; return 1 ;;
    *) PV_REASON="installing $agent $version failed (exit $rc): $(last_line "$(cat "$errf")")"; return 1 ;;
  esac
  if [[ "$bindir" != /* || ! -d "$bindir" ]]; then
    PV_REASON="installing $agent $version printed no usable bin dir: $(first_line "$bindir")"
    return 1
  fi
  if ! lines="$(bash "$AGENT_INSTALL" --env "$agent" "$version" 2>"$errf" </dev/null)" || [[ -z "$lines" ]]; then
    PV_REASON="could not read what a run of $agent $version must export: $(last_line "$(cat "$errf")")"
    return 1
  fi
  printf 'PATH=%s:%s\n' "$bindir" "$PATH" > "$envf" || die "cannot write $envf"
  while IFS= read -r kv; do
    case "$kv" in "none known:"*) continue ;; *) ;; esac  # a KEY=VALUE line, checked next
    if [[ ! "$kv" =~ ^[A-Z_][A-Z0-9_]*= ]]; then
      PV_REASON="agent-install.sh --env printed a line that is no KEY=VALUE: $(first_line "$kv")"
      return 1
    fi
    printf '%s\n' "$kv" >> "$envf" || die "cannot write $envf"
  done <<<"$lines"
  own_home "$agent" || return 1
  [[ -z "$HOME_LINE" ]] || printf '%s\n' "$HOME_LINE" >> "$envf" || die "cannot write $envf"
}

# ask_preflight <agent>: runs #2234's agent_preflight under RUN_ENV and sets
# PF_STATUS and PF_REASON.
ask_preflight() {
  local agent="$1" errf out rc
  PF_STATUS="not_run"
  errf="$NIGHT_DIR/logs/preflight-$agent.err"
  out="$([[ ${#RUN_ENV[@]} -eq 0 ]] || export "${RUN_ENV[@]}"; agent_preflight "$agent" 2>"$errf")"; rc=$?
  case "$rc" in
    0) ;;
    2) PF_REASON="preflight could not decide: $(first_line "$(cat "$errf")")"; return 0 ;;
    *) PF_REASON="preflight failed (exit $rc): $(first_line "$(cat "$errf")")"; return 0 ;;
  esac
  case "$out" in
    ok) PF_STATUS="ready" ;;
    not_run"$TAB"?*) PF_REASON="$(redact_home "${out#not_run"$TAB"}")" ;;
    *) PF_REASON="preflight printed an unparsable answer (want 'ok' or 'not_run<TAB><reason>'): $(first_line "$out")" ;;
  esac
  return 0
}

# select_cells <agent>: sets cells_json; returns 1 with PF_STATUS and PF_REASON
# when there is nothing to run.
select_cells() {
  local agent="$1" sel sel_err="$NIGHT_DIR/logs/select-$1.err"
  if ! sel="$("$OF" nightly select --agent "$agent" --cells "$CELLS_ARG" --repo-root "$REPO_ROOT" 2>"$sel_err")"; then
    PF_STATUS="not_run"; PF_REASON="cell selection failed: $(first_line "$(cat "$sel_err")")"
    return 1
  fi
  if [[ -z "$sel" ]]; then
    PF_STATUS="not_run"; PF_REASON="no observed cell matches --cells $CELLS_ARG"
    return 1
  fi
  cells_json="$(printf '%s\n' "$sel" | jq -R . | jq -sc .)" || die "cannot encode the cell list for $agent"
}

# preflight_latest <agent> <bin>: the --versions latest half of preflight_agent.
# Reads latest, latest_error and lat_rc; sets PF_* and cells_json. An install is
# the last thing it does before the auth preflight.
preflight_latest() {
  local agent="$1" bin="$2"
  if [[ "$bin" == "$CLI_VERSION_FROM_STORE" ]]; then
    PF_REASON="the version cannot be selected: $agent's driver uses a service that is already running, which an installed prefix does not reach"
    return 0
  fi
  if [[ -z "$latest" ]]; then
    if [[ "$lat_rc" == 3 ]]; then
      PF_REASON="the latest version is unknown: $agent has no release source"
    else
      PF_REASON="the latest version could not be looked up: ${latest_error:-of release latest printed nothing}"
    fi
    return 0
  fi
  PF_TESTED="$latest"
  select_cells "$agent" || return 0
  if [[ "$DRY_RUN" == 1 ]]; then
    if ! agent_install_recipe "$agent" || [[ "$AI_KIND" == none ]]; then
      PF_REASON="no install recipe for $agent (installed-only)"
      return 0
    fi
  else
    if ! prepare_version "$agent" "$latest"; then PF_REASON="$PV_REASON"; return 0; fi
    load_env "$(env_file "$agent" "$latest")"
  fi
  ask_preflight "$agent"
  RUN_ENV=()
}

# preflight_agent <agent>: sets PF_STATUS (ready|not_run), PF_REASON,
# PF_INSTALLED (what the host's own PATH resolves), PF_TESTED (the version under
# test; empty with --versions installed) and cells_json.
preflight_agent() {
  local agent="$1" arm bin field errf
  PF_STATUS="not_run"; PF_REASON=""; PF_INSTALLED=""; PF_TESTED=""
  if ! arm="$(table_arm "$agent")"; then
    PF_REASON="no CLI-version arm for $agent in precheck.sh: the rig cannot drive it"
    return 0
  fi
  bin="${arm% *}"; field="${arm#* }"
  errf="$NIGHT_DIR/logs/version-$agent.err"
  if ! PF_INSTALLED="$(resolve_cli_version "$agent" "$bin" "$field" 2>"$errf")"; then
    PF_INSTALLED=""
    # A latest night installs what it tests, so an agent missing here is no
    # obstacle to it.
    if [[ "$VERSIONS" == installed ]]; then
      PF_REASON="$(first_line "$(cat "$errf")")"
      return 0
    fi
  fi
  if [[ ! -f "$REPO_ROOT/replaydata/agents/$agent/driver-interactive.sh" && ! -f "$REPO_ROOT/replaydata/agents/$agent/driver.sh" ]]; then
    PF_REASON="no driver: replaydata/agents/$agent has neither driver-interactive.sh nor driver.sh"
    return 0
  fi
  if [[ "$SHARED_HOST" == 1 ]] && grep -qxF -- "$agent" <<<"$UNISOLATABLE"; then
    PF_REASON="shared config host: a live $agent cell writes the recording daemon's hook or plugin config into the real home (righome.Unisolatable: it cannot be isolated), so every other session here would post to the recording daemon"
    return 0
  fi
  if [[ "$VERSIONS" == latest ]]; then preflight_latest "$agent" "$bin"; return 0; fi
  ask_preflight "$agent"
  if [[ "$PF_STATUS" == "ready" ]]; then select_cells "$agent" || return 0; fi
}

UNISOLATABLE="$("$OF" nightly unisolatable)" || die "\`of nightly unisolatable\` failed"
[[ -n "$UNISOLATABLE" ]] || die "\`of nightly unisolatable\` listed no column: refusing, because an empty list would skip nothing"

# --- agent list ----------------------------------------------------------------
if [[ -n "$AGENTS_ARG" ]]; then
  AGENT_LIST="$(printf '%s\n' "$AGENTS_ARG" | tr ',' '\n' | awk 'NF && !seen[$0]++')"
else
  AGENT_LIST="$("$OF" status --json --repo-root "$REPO_ROOT" | jq -r '.agents[]')" || die "\`of status\` could not list the agents"
  [[ -n "$AGENT_LIST" ]] || die "\`of status\` listed no agents"
fi

write_night_json "" null "" || die "cannot write night.json"

# record_agent <agent> <status> <reason> <installed> <latest> <latest_error> <cells-json> <tested>
# An agent that will run in a home of its own starts with an unchecked login.
record_agent() {
  local login=""
  if [[ "$2" == ready && -n "$OWN_HOMES" && -d "$OWN_HOMES/$1" ]]; then login=unchecked; fi
  jq -nc --arg agent "$1" --arg status "$2" --arg reason "$3" --arg installed "$4" \
    --arg verified "$(jq -r --arg a "$1" '.[$a] // ""' <<<"$VERIFIED_JSON")" \
    --arg latest "$5" --arg latest_error "$6" --argjson cells "$7" --arg tested "$8" --arg login "$login" \
    '{agent: $agent, installed: $installed, verified: $verified, latest: $latest,
      latest_error: $latest_error, status: $status, reason: $reason, cells: $cells, tested: $tested, login: $login}' >> "$AGENTS_JSONL"
}

# check_logins: records, for every agent that ran in a home of its own, whether
# its login survived the night.
check_logins() {
  local agent problem
  for agent in $(jq -r 'select(.login == "unchecked") | .agent' "$AGENTS_JSONL"); do
    problem="$(night_home_problem "$agent" "$OWN_HOMES/$agent")"
    [[ -z "$problem" ]] || echo "nightly: $agent: $problem" >&2
    jq -c --arg a "$agent" --arg login "${problem:-ok}" 'if .agent == $a then .login = $login else . end' "$AGENTS_JSONL" > "$AGENTS_JSONL.tmp" &&
      mv "$AGENTS_JSONL.tmp" "$AGENTS_JSONL" || die "cannot record the login check of $agent"
  done
}

for agent in $AGENT_LIST; do
  latest=""; latest_error=""
  lat_out="$("$OF" release latest "$agent" --repo-root "$REPO_ROOT" 2>"$NIGHT_DIR/logs/latest-$agent.err")"; lat_rc=$?
  case "$lat_rc" in
    0) latest="$lat_out" ;;
    3) ;;  # kind none: no release source on purpose; latest stays empty and the report shows "-"
    *) latest_error="$(first_line "$(cat "$NIGHT_DIR/logs/latest-$agent.err")")"
       [[ -n "$latest_error" ]] || latest_error="of release latest exited $lat_rc" ;;
  esac
  cells_json="[]"
  preflight_agent "$agent"
  [[ "$PF_STATUS" == "ready" ]] || cells_json="[]"
  record_agent "$agent" "$PF_STATUS" "$PF_REASON" "$PF_INSTALLED" "$latest" "$latest_error" "$cells_json" "$PF_TESTED" ||
    die "cannot record $agent"
done
write_night_json "" null "" || die "cannot write night.json"

# control_column <tested> <verified>: the version a control run would use, or
# "none (<why>)".
control_column() {
  local plan
  plan="$("$OF" nightly control --tested "$1" --verified "$2" --version-only)" || return 1
  case "$plan" in
    run"$TAB"?*) printf '%s\n' "${plan#run"$TAB"}" ;;
    none"$TAB"?*) printf 'none (%s)\n' "${plan#none"$TAB"}" ;;
    *) return 1 ;;
  esac
}

if [[ "$DRY_RUN" == 1 && "$VERSIONS" == latest ]]; then
  echo "nightly dry run: ref $(git -C "$REPO_ROOT" rev-parse --short HEAD), host $HOST, cells=$CELLS_ARG, shared-host=$SHARED_HOST, versions=latest (nothing was installed)"
  while IFS= read -r entry; do
    control="$(control_column "$(jq -r .tested <<<"$entry")" "$(jq -r .verified <<<"$entry")")" || die "\`of nightly control\` could not name a control version"
    jq -r --arg control "$control" 'def dash: if . == "" then "-" else . end;
      [.agent, (.installed | dash), (.tested | dash), $control,
       (if .status == "ready" then "READY: \(.cells | length) cell(s)" else "NOT RUN: " + .reason end)] | @tsv' <<<"$entry" ||
      die "cannot render the census"
  done < "$AGENTS_JSONL" > "$NIGHT_DIR/census.tsv"
  { printf 'agent\tinstalled\tunder test\tcontrol\tstatus\n'; cat "$NIGHT_DIR/census.tsv"; } | column -t -s "$TAB"
  exit 0
fi
if [[ "$DRY_RUN" == 1 ]]; then
  echo "nightly dry run: ref $(git -C "$REPO_ROOT" rev-parse --short HEAD), host $HOST, cells=$CELLS_ARG, shared-host=$SHARED_HOST"
  jq -r '.agents[] | [.agent, (.installed | if . == "" then "-" else . end), (.verified | if . == "" then "-" else . end),
      (if .latest != "" then .latest elif .latest_error == "" then "-" else "unknown (" + .latest_error + ")" end),
      (if .status == "ready" then "READY: \(.cells | length) cell(s)" else "NOT RUN: " + .reason end)] | @tsv' \
    "$NIGHT_DIR/night.json" | { printf 'agent\tinstalled\tverified\tlatest\tstatus\n'; cat; } | column -t -s "$(printf '\t')"
  exit 0
fi

# --- coexist mode ----------------------------------------------------------------
if [[ "$VERSIONS" == latest ]]; then
  OWN_TMUX="$(mktemp -d /tmp/irr-tmux.XXXXXX)" || die "cannot create the night's tmux directory"
  # A set TMUX names a server outright and would win over TMUX_TMPDIR.
  unset TMUX TMUX_PANE
fi
if [[ -z "${IRRLICHT_ONBOARD_HOME:-}" ]]; then
  IRRLICHT_ONBOARD_HOME="$(mktemp -d /tmp/irr-night.XXXXXX)" || die "cannot create a coexist home"
  OWN_HOME="$IRRLICHT_ONBOARD_HOME"
fi
if [[ -z "${IRRLICHT_ONBOARD_BIND_ADDR:-}" ]]; then
  port=7850
  while (( port < 7900 )) && lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; do port=$((port + 1)); done
  (( port < 7900 )) || die "no free coexist port in 7850-7899"
  IRRLICHT_ONBOARD_BIND_ADDR="127.0.0.1:$port"
fi
export IRRLICHT_ONBOARD_HOME IRRLICHT_ONBOARD_BIND_ADDR
mkdir -p "$NIGHT_DIR/no-claude-history" || die "cannot create $NIGHT_DIR/no-claude-history"

# --- re-drive ---------------------------------------------------------------------
# run_attempt <agent> <cell> <n> <version> [control]: runs run-cell.sh once and
# appends the facts to cells.jsonl; sets ATTEMPT_OUTCOME. <version> is the one to
# put on PATH (prepare_version made it ready), empty for whatever is installed.
# The wait is keyed on the EXIT= marker this script writes into its own
# per-attempt log, and bounded by CELL_TIMEOUT.
run_attempt() {
  local agent="$1" cell="$2" n="$3" version="$4" role="${5:-}" vstart="" vend="" tag runs_root log pid rc deadline timed_out=0
  local bundle="" mver="" err="" fcode="" stderr_txt="" cexit="null" caxes="[]" creason="" sexit="null" sreason="" svers="[]"
  tag="$agent-$cell-${role:-$n}"
  RUN_ENV=()
  if [[ -n "$version" ]]; then
    load_env "$(env_file "$agent" "$version")"
    RUN_ENV+=("TMUX_TMPDIR=$OWN_TMUX")
  fi
  # NO CLAUDE HISTORY (header).
  [[ "$agent" == claudecode ]] || RUN_ENV+=("CLAUDE_CONFIG_DIR=$NIGHT_DIR/no-claude-history")
  runs_root="$NIGHT_DIR/runs/$tag"
  log="$NIGHT_DIR/logs/$tag.log"
  : > "$log"
  env ${RUN_ENV[@]+"${RUN_ENV[@]}"} "IRRLICHT_ONBOARD_RUNS_DIR=$runs_root" bash "$RUN_CELL" "$agent" "$cell" >> "$log" 2>&1 &
  pid=$!
  deadline=$(( $(date +%s) + CELL_TIMEOUT ))
  while kill -0 "$pid" 2>/dev/null; do
    if (( $(date +%s) >= deadline )); then
      timed_out=1
      kill -TERM "$pid" 2>/dev/null
      for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30; do
        kill -0 "$pid" 2>/dev/null || break
        sleep 1
      done
      kill -KILL "$pid" 2>/dev/null
      break
    fi
    sleep 1
  done
  wait "$pid"; rc=$?
  [[ "$timed_out" == 1 ]] && rc=124
  echo "EXIT=$rc" >> "$log"

  local manifest
  manifest="$(find "$runs_root" -mindepth 3 -maxdepth 3 -name run-manifest.json -type f 2>/dev/null | sort | head -n1)"
  if [[ -n "$manifest" ]]; then
    bundle="$(dirname "$manifest")"
    mver="$(jq -r '.verdict // ""' "$manifest" 2>/dev/null)"
    err="$(jq -r '.error // ""' "$manifest" 2>/dev/null)"
    vstart="$(jq -r '.agent_cli_version_start // ""' "$manifest" 2>/dev/null)"
    vend="$(jq -r '.agent_cli_version_end // ""' "$manifest" 2>/dev/null)"
    [[ -n "$mver" ]] || mver="UNREADABLE"
  fi
  if [[ "$mver" == "ERROR" ]]; then
    fcode="$(bash "$CLASSIFY" "$bundle" 2>/dev/null | jq -r '.code // ""' 2>/dev/null)"
  fi
  if [[ -z "$mver" ]]; then
    stderr_txt="$(first_line "$(grep -v '^EXIT=' "$log" | awk 'NF' | tail -n 3 | tr '\n' ' ')")"
  fi
  if [[ "$mver" == "STAGED" ]]; then
    svers="$(session_versions "$agent" "$bundle" "$tag")"
    # The judge reads this file by its name (readCheckFacts in cmd/of/nightly.go).
    local checkj="$NIGHT_DIR/logs/$tag.check.json" checke="$NIGHT_DIR/logs/$tag.check.err"
    "$OF" record check "$bundle" --json --repo-root "$REPO_ROOT" > "$checkj" 2> "$checke"
    cexit=$?
    caxes="$(jq -c '[.axes[]? | select(.verdict == "fail") | .axis]' "$checkj" 2>/dev/null)" || caxes="[]"
    [[ -n "$caxes" ]] || caxes="[]"
    creason="$(jq -r '.reason // ([.axes[]? | select(.verdict == "ungradable") | .axis + ": " + .reason] | join("; "))' "$checkj" 2>/dev/null)"
    [[ -n "$creason" ]] || creason="$(first_line "$(cat "$checke")")"
    creason="$(redact_home "$creason")"
    if [[ "$cexit" == 0 ]]; then
      sexit=0
      sreason="$(shape_cell "$agent" "$cell" "$bundle" "$tag")" || sexit=$?
    fi
  fi
  local rel=""
  [[ -n "$bundle" ]] && rel="${bundle#"$NIGHT_DIR"/}"
  local line
  line="$(jq -nc --arg agent "$agent" --arg cell "$cell" --argjson attempt "$n" --argjson rc "$rc" \
    --arg mver "$mver" --arg err "$err" --arg fcode "$fcode" --arg stderr "$stderr_txt" \
    --argjson cexit "$cexit" --argjson caxes "$caxes" --arg creason "$creason" \
    --argjson sexit "$sexit" --arg sreason "$sreason" --arg bundle "$rel" \
    --arg role "$role" --arg vreq "$version" --arg vstart "$vstart" --arg vend "$vend" \
    --argjson svers "$svers" \
    '{agent: $agent, cell: $cell, attempt: $attempt, run_rc: $rc, manifest_verdict: $mver,
      error: $err, failure_code: $fcode, stderr: $stderr, check_exit: $cexit, check_axes: $caxes,
      check_reason: $creason, shape_exit: $sexit, shape_reason: $sreason, bundle: $bundle,
      role: $role, version_requested: $vreq, version_start: $vstart, version_end: $vend,
      session_versions: $svers}')" ||
    die "cannot encode the attempt $tag"
  printf '%s\n' "$line" >> "$NIGHT_DIR/cells.jsonl" || die "cannot append to cells.jsonl"
  local graded
  graded="$("$OF" nightly grade <<<"$line")" || die "\`of nightly grade\` could not read the attempt $tag it was handed: the driver and the judge disagree"
  ATTEMPT_OUTCOME="${graded%%$'\t'*}"
  ATTEMPT_FCODE="$fcode"
  ATTEMPT_RC="$rc"
  echo "nightly: $agent/$cell ${role:-attempt $n}${version:+ on $version}: $ATTEMPT_OUTCOME"
}

# session_versions <agent> <bundle> <tag>: prints, as a JSON array, the versions
# that wrote the staged sessions, read by the agent's own session-versions.sh.
# The CLI on PATH is not proof: a codex TUI hands its sessions to a background
# server that updates itself (#2233). [] when the agent has no such script;
# ["unknown"] when it has one that could not answer.
session_versions() {
  local agent="$1" bundle="$2" tag="$3" script folder t out
  script="$REPO_ROOT/replaydata/agents/$agent/session-versions.sh"
  [[ -f "$script" ]] || { echo "[]"; return 0; }
  folder="$(jq -r '.scenario // ""' "$bundle/run-manifest.json" 2>/dev/null)"
  t="$(find "$bundle/replaydata/agents/$agent/scenarios/$folder" -maxdepth 1 -name 'transcript.jsonl*' -type f 2>/dev/null | head -n1)"
  if ! out="$(bash "$script" "$t" 2>"$NIGHT_DIR/logs/$tag.session-versions.err")" || [[ -z "$out" ]]; then
    out="unknown"
  fi
  jq -Rnc '[inputs | select(. != "")]' <<<"$out"
}

# shape_cell <agent> <cell> <bundle> <tag>: diffs the staged transcript's format
# against the cell's newest committed recording. Prints the reason (home paths
# redacted); its exit status is `of shape`'s (0 unchanged, 1 changed, 2 could not
# look; a missing baseline is 2, never "unchanged").
shape_cell() {
  local agent="$1" cell="$2" bundle="$3" tag="$4" folder rec base staged out
  folder="$(jq -r '.scenario // ""' "$bundle/run-manifest.json" 2>/dev/null)"
  rec="$(jq -r --arg c "$cell" --arg a "$agent" '.scenarios[] | select(.name == $c) | .cells[$a].recording_name // ""' \
    "$NIGHT_DIR/logs/status-$agent.json" 2>/dev/null)"
  if [[ -z "$folder" || -z "$rec" ]]; then
    echo "no committed recording of the cell to diff against"
    return 2
  fi
  base="$REPO_ROOT/replaydata/agents/$agent/scenarios/$folder/recordings/$rec"
  staged="$bundle/replaydata/agents/$agent/scenarios/$folder"
  out="$("$OF" shape "$staged" --against "$base" --agent "$agent" --json 2>"$NIGHT_DIR/logs/$tag.shape.err")"
  case "$?" in
    0) return 0 ;;
    1) first_line "$(jq -r '[("record_types", "key_paths", "tool_names") as $k |
           ((.[$k].added // [])[] | "+\($k) \(.)"), ((.[$k].removed // [])[] | "-\($k) \(.)")] | .[:6] | join("; ")' <<<"$out")"
       return 1 ;;
    *) first_line "$(cat "$NIGHT_DIR/logs/$tag.shape.err")"; return 2 ;;
  esac
}

# check_halt <agent> <cell>: sets HALT_REASON when the attempt just run leaves
# the host unsafe to drive another live cell on.
check_halt() {
  local why=""
  if [[ "$ATTEMPT_RC" == 124 ]]; then why="timeout"; else
    case "$ATTEMPT_FCODE" in
      managed_file_restore_failed | driver_session_leaked | driver_teardown_unverifiable | working_tree_dirty) why="$ATTEMPT_FCODE" ;;
      *) ;; # any other failure leaves the host usable
    esac
  fi
  [[ -z "$why" ]] || { HALT_REASON="halted after $1/$2: $why"; echo "nightly: $HALT_REASON; no further live cell will be driven" >&2; }
  return 0
}

# record_halted <agent> <cell>: a cell never driven because of HALT_REASON.
record_halted() {
  jq -nc --arg agent "$1" --arg cell "$2" --arg why "$HALT_REASON" \
    '{agent: $agent, cell: $cell, attempt: 1, halted: $why}' >> "$NIGHT_DIR/cells.jsonl" ||
    die "cannot append to cells.jsonl"
  echo "nightly: $1/$2 not driven: $HALT_REASON"
}

# record_control_not_run <agent> <cell> <version> <field> <reason>: a control run
# that was due and never started. <field> is `not_run` or `halted`.
record_control_not_run() {
  jq -nc --arg agent "$1" --arg cell "$2" --arg v "$3" --arg field "$4" --arg why "$5" \
    '{agent: $agent, cell: $cell, attempt: 1, role: "control", version_requested: $v, ($field): $why}' >> "$NIGHT_DIR/cells.jsonl" ||
    die "cannot append to cells.jsonl"
  echo "nightly: $1/$2 control on $3 not run: $5"
}

# prepare_control <agent> <version>: installs the control version and runs the
# agent's preflight under it, once per agent and night. Returns 1 with
# CONTROL_REASON when no control can run.
CONTROL_FOR=""
CONTROL_REASON=""
prepare_control() {
  local key="$1 $2"
  if [[ "$CONTROL_FOR" != "$key" ]]; then
    CONTROL_FOR="$key"; CONTROL_REASON=""
    if ! prepare_version "$1" "$2"; then
      CONTROL_REASON="$PV_REASON"
    else
      load_env "$(env_file "$1" "$2")"
      ask_preflight "$1"
      [[ "$PF_STATUS" == ready ]] || CONTROL_REASON="preflight on $2: $PF_REASON"
    fi
  fi
  [[ -z "$CONTROL_REASON" ]]
}

# control_run <agent> <cell> <tested> <verified>: runs the cell's control when the
# judge says one is due.
control_run() {
  local agent="$1" cell="$2" plan version
  plan="$(jq -c --arg a "$agent" --arg c "$cell" 'select(.agent == $a and .cell == $c)' "$NIGHT_DIR/cells.jsonl" |
    "$OF" nightly control --tested "$3" --verified "$4")" || die "\`of nightly control\` could not read the attempts of $agent/$cell: the driver and the judge disagree"
  case "$plan" in
    run"$TAB"?*) version="${plan#run"$TAB"}" ;;
    none"$TAB"?*) return 0 ;;
    *) die "\`of nightly control\` printed an unparsable answer: $plan" ;;
  esac
  if [[ -n "$HALT_REASON" ]]; then record_control_not_run "$agent" "$cell" "$version" halted "$HALT_REASON"; return 0; fi
  if ! prepare_control "$agent" "$version"; then record_control_not_run "$agent" "$cell" "$version" not_run "$CONTROL_REASON"; return 0; fi
  run_attempt "$agent" "$cell" 1 "$version" control
  check_halt "$agent" "$cell (control on $version)"
}

for agent in $AGENT_LIST; do
  entry="$(jq -c --arg a "$agent" 'select(.agent == $a)' "$AGENTS_JSONL")"
  [[ "$(jq -r '.status' <<<"$entry")" == "ready" ]] || continue
  "$OF" status --agent "$agent" --json --repo-root "$REPO_ROOT" > "$NIGHT_DIR/logs/status-$agent.json" 2>/dev/null ||
    echo "nightly: warning: \`of status\` failed for $agent; its format diffs will not run" >&2
  tested="$(jq -r '.tested' <<<"$entry")"
  verified="$(jq -r '.verified' <<<"$entry")"
  for cell in $(jq -r '.cells[]' <<<"$entry"); do
    if [[ -n "$HALT_REASON" ]]; then record_halted "$agent" "$cell"; continue; fi
    run_attempt "$agent" "$cell" 1 "$tested"
    check_halt "$agent" "$cell"
    # A halt means no retry either: a second live cell would start on a config
    # that was not restored or beside a leaked session.
    if [[ -z "$HALT_REASON" && "$ATTEMPT_OUTCOME" == "red" ]]; then
      run_attempt "$agent" "$cell" 2 "$tested"
      check_halt "$agent" "$cell"
      if [[ "$VERSIONS" == latest ]]; then control_run "$agent" "$cell" "$tested" "$verified"; fi
    fi
  done
done

# --- end of night ------------------------------------------------------------------
REF_END="$(git -C "$REPO_ROOT" rev-parse HEAD)" || die "cannot read HEAD at the end of the night"
rd_status="$(git -C "$REPO_ROOT" status --porcelain -- replaydata)" || die "git status failed at the end of the night"
check_logins
RD_CHANGED=false
[[ -n "$rd_status" ]] && RD_CHANGED=true
write_night_json "$REF_END" "$RD_CHANGED" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" || die "cannot write night.json"
: > "$NIGHT_DIR/complete" || die "cannot write the complete marker"
echo "nightly: night recorded to $NIGHT_DIR"
echo "nightly: judge it with: $OF nightly report $NIGHT_DIR"
exit 0
