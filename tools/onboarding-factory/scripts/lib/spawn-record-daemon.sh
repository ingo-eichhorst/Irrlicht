#!/usr/bin/env bash
# spawn-record-daemon.sh — the recording daemon's whole lifecycle, owned once.
#
# Two scripts record fixtures against an `irrlichd --record` daemon:
# run-cell.sh (one adapter) and run-cell-multi.sh (a cross-adapter pair). Both
# need the same five things — the same env assembly, the same spawn, the same
# socket-ready wait, the same INT→TERM→KILL shutdown ladder, and the same
# snapshot/restore of the shared agent config the daemon rewrites. Each used to
# carry its own copy, so a recorder-lifecycle fix reached only whichever script
# the author happened to be editing: #1178's config snapshot landed in
# run-cell.sh alone, and the cross-adapter recorder would still have exited
# leaving the user's ~/.claude/settings.json repointed at a dead port (#1214).
#
# Usage — one call to start, one to stop:
#   source "$SCRIPT_DIR/lib/spawn-record-daemon.sh"
#   spawn_record_daemon "$DAEMON" "$STAGING" "$BIND_ADDR" "$ONBOARD_HOME" "$ADAPTERS" || exit 1
#   ... drive the agent ...
#   stop_record_daemon                   # drain before reading the recording
#
# The EXIT trap is the lib's, both halves: spawn_record_daemon arms
# stop_record_daemon (so any failure between spawn and drain still shuts the
# daemon down and hands the user's config back), and stop_record_daemon disarms
# it. Callers never write `trap` themselves.
#
# One exception, and it is a hand-over rather than a second writer: a caller
# whose own action must run on EVERY exit names its handler in
# RECORD_DAEMON_EXIT_HANDLER (after sourcing). This lib then never touches the
# trap. It sets RECORD_DAEMON_TRAP_ARMED to 1 where it would have armed and to 0
# where it would have disarmed, and the handler calls stop_record_daemon while
# that reads 1. run-bundle.sh is the one such handler (#2223): with a plain
# `trap - EXIT` here, every exit after the explicit stop_record_daemon (the
# replay, the manifest) ran with no trap at all, so the run bundle could not be
# guaranteed on any of them.
#
# Artifacts it writes under <staging>:
#   daemon.log           — the daemon's stdout+stderr
#   daemon.shutdown      — how it ended: sigint | sigterm | sigkill | unknown
#   managed-file-backup/  — the pre-run copy of the shared agent config
#   recordings/          — IRRLICHT_RECORDINGS_DIR (the caller mkdir -p's it)

# shellcheck source-path=SCRIPTDIR
# shellcheck source=managed-file-snapshot.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/managed-file-snapshot.sh"
# shellcheck source=adapter-slug.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/adapter-slug.sh"

# State published for the caller (and read back by stop_record_daemon).
RECORD_DAEMON_PID=""
# The state-store wipe's switch (record_daemon_wipe_state_stores). Reset here,
# on source, so a value exported from the operator's shell can never arm it:
# only a caller that sets it AFTER sourcing this lib does — run-cell.sh, for an
# opencode-v2 cell (#2109). spawn-record-daemon_test.sh asserts the reset.
RECORD_DAEMON_WIPE_STATE_STORES=0
RECORD_DAEMON_SOCK=""
RECORD_DAEMON_STAGING=""
RECORD_DAEMON_START_GATE=""
# The EXIT-trap hand-over (see the header). Reset on source for the same reason
# as the wipe switch: only a caller that sets it after sourcing gets it.
RECORD_DAEMON_EXIT_HANDLER=""
RECORD_DAEMON_TRAP_ARMED=0

# Test boundary called after fork and before the parent stores $!. Production
# does nothing. A test overrides it to simulate EXIT at that exact boundary.
record_daemon_after_fork() { return 0; }

# Poll knobs, read at call time. The defaults ARE the production timings; they
# are overridable only so the unit tests can drive the ladder without spending
# the grace periods in real seconds. Each loop keeps its own tick DEFAULT;
# RECORD_DAEMON_POLL_TICK_S overrides them together.
#   RECORD_DAEMON_SOCK_TICKS = 40 × 0.25s = 10s for the socket to appear
#   RECORD_DAEMON_INT_TICKS  = 12 × 0.5s  = 6s grace after INT, i.e. the
#                                           recorder's 5s flush interval + 1s slack
#   RECORD_DAEMON_TERM_TICKS =  6 × 0.5s  = 3s grace after TERM

# record_daemon_sock <irrlicht-home> prints the unix socket the daemon will
# listen on. A non-empty home is coexist mode (the daemon keeps its socket,
# addr file and state under there); empty means the production layout.
record_daemon_sock() {
  local home="${1:-}"
  if [[ -n "$home" ]]; then
    printf '%s\n' "$home/irrlichd.sock"
  else
    printf '%s\n' "$HOME/.local/share/irrlicht/irrlichd.sock"
  fi
  return 0
}

# The kernel copies a bind address into sockaddr_un.sun_path, which is 104
# bytes on macOS INCLUDING the terminator, so 103 is the longest path that
# binds. Over that, irrlichd exits(1) inside setupUnixSocket before it opens
# anything else, and this script sees only wait_for_record_daemon's generic
# "daemon socket never appeared" ten seconds later. Refuse by name instead,
# BEFORE the managed-file snapshot: a daemon that cannot bind must not reach
# the user's agent config at all.
RECORD_DAEMON_SOCK_MAX=103

record_daemon_require_bindable_sock() {
  local sock="$1"
  [[ -n "$sock" ]] || {
    echo "spawn-record-daemon: empty daemon socket path" >&2
    return 1
  }
  if (( ${#sock} > RECORD_DAEMON_SOCK_MAX )); then
    echo "spawn-record-daemon: daemon socket path is ${#sock} bytes, over the" \
      "${RECORD_DAEMON_SOCK_MAX}-byte AF_UNIX limit, so the daemon cannot bind it:" >&2
    echo "  $sock" >&2
    echo "  point IRRLICHT_ONBOARD_HOME at a shorter directory (e.g. /tmp/irr-onb)" >&2
    return 1
  fi
  return 0
}

# record_daemon_refuse_live_sock <sock> refuses (returns 1, saying why) when a
# daemon already answers HTTP on the socket this run's daemon is about to bind.
# Two daemons on one IRRLICHT_HOME share its socket, addr file, consent file
# and state stores; the run's hooks, and its fixture, would be split between
# them. The opencode-v2 column (#2109) makes it concrete: its home is the
# OpenCode sandbox's own $HOME/.local/share/irrlicht, which is also where a
# sandbox QA daemon (qa-run.sh) lives. A socket file nobody answers on is
# stale and is not refused — the daemon replaces it. Checked BEFORE the
# managed-file snapshot, like the socket-length guard: a run that must not
# start must not touch the user's agent config either.
record_daemon_refuse_live_sock() {
  local sock="$1" code
  [[ -S "$sock" ]] || return 0
  code="$(curl -s -m 2 --unix-socket "$sock" -o /dev/null -w '%{http_code}' http://localhost/api/v1/sessions 2>/dev/null || true)" # NOSONAR (shell:S5332) — a unix-socket probe; no TLS listener exists
  if [[ -n "$code" && "$code" != "000" ]]; then
    echo "spawn-record-daemon: a daemon already answers on $sock (HTTP $code) — another" >&2
    echo "  irrlichd owns this IRRLICHT_HOME. Stop it, or record under a different home; two" >&2
    echo "  daemons on one home split the run's hooks and state between them" >&2
    return 1
  fi
  return 0
}

# record_daemon_wipe_state_stores <irrlicht-home> removes the state stores a
# recording daemon persists under its IRRLICHT_HOME — instances/, sessions/
# and cost/, core/cmd/irrlichd/paths.go's stateStoreDir names — so a daemon
# started there restores no session an EARLIER daemon left behind.
# spawn_record_daemon calls it, after both socket guards, when the caller sets
# RECORD_DAEMON_WIPE_STATE_STORES=1; run-cell.sh does that for the opencode-v2
# column only (#2109): that column's home is a shared one (the OpenCode
# sandbox's), and a restored 2.x session binds to the one live service pid
# (OwnsSharedPID), so it reads as alive in the raw recording. Nothing else in
# the home is touched: not the consent file, not the addr file, not the socket.
#
# It refuses an empty or relative home, and any home whose canonical path does
# not end in /.local/share/irrlicht — the only shape prerequisites.md documents
# (<the service's HOME>/.local/share/irrlicht). The home is typed by hand, and
# this runs inside spawn, before the driver's beacon preflight could notice a
# wrong one: IRRLICHT_ONBOARD_HOME=$HOME would otherwise remove ~/sessions,
# ~/cost and ~/instances (#2109 review F1). Canonical, so a correctly named
# symlink to some other directory is refused too.
#
# It also refuses the PRODUCTION default home ($HOME/.local/share/irrlicht),
# which has that shape: the production daemon (IRRLICHT_HOME unset) keeps its
# per-session ledgers in that sessions/ (core/cmd/irrlichd/paths.go), and an
# opencode-v2 run against a 2.x service under the operator's own HOME would
# point IRRLICHT_ONBOARD_HOME exactly there. Review of #2109's P5a traced that
# path; the refusal is the fix.
record_daemon_wipe_state_stores() {
  local home="$1" d removed="" real prod
  if [[ "$home" != /* ]]; then
    echo "spawn-record-daemon: refusing to wipe state stores under '$home' — not an absolute IRRLICHT_HOME" >&2
    return 1
  fi
  real="$(cd "$home" 2>/dev/null && pwd -P || printf '%s' "$home")"
  if [[ "$real" != */.local/share/irrlicht ]]; then
    echo "spawn-record-daemon: refusing to wipe state stores under $home — its canonical path" >&2
    echo "  ($real) does not end in /.local/share/irrlicht. The opencode-v2 home is the 2.x" >&2
    echo "  service's \$HOME/.local/share/irrlicht (replaydata/agents/opencode-v2/prerequisites.md)" >&2
    return 1
  fi
  prod="$(cd "$HOME/.local/share/irrlicht" 2>/dev/null && pwd -P || printf '%s' "$HOME/.local/share/irrlicht")"
  if [[ "$real" == "$prod" ]]; then
    echo "spawn-record-daemon: refusing to wipe $home — it is the PRODUCTION daemon's home, whose" >&2
    echo "  sessions/ holds its session ledgers. The opencode-v2 rig records only against a 2.x" >&2
    echo "  service that does NOT run under your own HOME (replaydata/agents/opencode-v2/prerequisites.md)" >&2
    return 1
  fi
  for d in instances sessions cost; do
    if [[ -e "$home/$d" ]]; then
      rm -rf "${real:?}/$d" || { echo "spawn-record-daemon: could not remove $real/$d" >&2; return 1; }
      removed+="${removed:+ }$d/"
    fi
  done
  echo "spawn-record-daemon: wiped the daemon state stores under $home (${removed:-none were present})"
  return 0
}

# record_daemon_env <recordings-dir> <bind-addr> [<irrlicht-home>] prints the
# daemon's environment, one NAME=VALUE per line, for `env` to apply. One per
# line (rather than an array) so it can be asserted directly by the unit tests;
# spaces in a value survive, a literal newline in one would not — no caller can
# produce one (a bind address, and paths under the repo root).
#
# grant-all: the consent-first permission gate (#570) would otherwise leave a
# fresh recording daemon monitoring nothing until a wizard is answered —
# fixtures must never hang on consent.
# IRRLICHT_ALLOW_SHARED_CONFIG_WRITES: since #1449 a grant-all daemon refuses,
# by default, to run an Apply that writes a shared user config outside its own
# isolated home — because a hand-started dev daemon doing that is what left the
# reporter's ~/.claude/settings.json pointing at three dead ports. This rig is
# the one caller entitled to lift it, and the entitlement is earned two lines
# down in spawn_record_daemon: snapshot_managed_files backs up every one of
# those files first and the EXIT trap hands them back. Keep the two together —
# if the snapshot ever stops running, this must stop being set.
# adapter_slug_to_daemon_name (lib/adapter-slug.sh, sourced above) translates
# a column slug to the daemon's agent.Identity.Name. This is not cosmetic:
# record_adapter_names feeds straight into PermissionService.Start's
# EXACT-STRING recordAdapters lookup (permission_service.go,
# scopedOutByRecordAdapters), so a mismatched name doesn't fail loudly — it
# silently scopes OUT the very adapter the run is recording. A first cut of
# #1769 shipped IRRLICHT_RECORD_ADAPTERS=claudecode unmodified and was caught
# only by a review subagent driving the real PermissionService end to end:
# recording a claudecode cell would have withheld claudecode's OWN
# hooks/statusline/instructions grants, breaking every hook-delivered signal in
# that adapter's recordings — the one adapter this issue exists to protect.
# opencode-v2 (#2109) and deepseek-harness are the same divergence; the map
# lives in adapter-slug.sh so every lib that needs it reads one copy.

# record_adapter_names <comma-separated-slugs> translates each onboarding-
# factory adapter slug to its daemon identity name (adapter_slug_to_daemon_name
# above) and rejoins with commas, for IRRLICHT_RECORD_ADAPTERS. Empty input
# prints nothing.
record_adapter_names() {
  local slugs="$1" out="" slug
  [[ -z "$slugs" ]] && return 0
  local IFS=','
  # shellcheck disable=SC2206  # word-splitting on IFS=',' is the point: each
  # element is a bare adapter slug (no spaces, no glob metacharacters).
  local parts=($slugs)
  for slug in "${parts[@]}"; do
    [[ -z "$slug" ]] && continue
    if [[ -z "$out" ]]; then out="$(adapter_slug_to_daemon_name "$slug")"
    else out="$out,$(adapter_slug_to_daemon_name "$slug")"; fi
  done
  printf '%s' "$out"
}

# IRRLICHT_RECORD_ADAPTERS is emitted only when the caller names adapters
# (comma-separated, translated to daemon identity names by
# record_adapter_names). Since #1449's ALLOW_SHARED_CONFIG_WRITES lifts the
# shared-config guard for EVERY adapter, not just the one this call is
# recording, grant-all used to auto-grant and Apply every OTHER adapter's
# hook installer too — including claudecode's, which is one of
# righome.Unisolatable's structurally unrelocatable adapters and so
# repointed the operator's REAL ~/.claude/settings.json at this daemon for
# the run's whole duration, whatever adapter was actually being recorded
# (#1769). Naming the adapter(s) here narrows PermissionService's grant-all
# auto-grant to them, closing that window; run-cell.sh and run-cell-multi.sh
# are the callers, threading their own $ADAPTER / $ADAPTERS through.
# IRRLICHT_HOME is emitted only in coexist mode; IRRLICHT_READY_SESSION_TTL only
# when the caller set one (idle-survival cells shrink the 30-min production
# default to a recordable window), because an explicit env array would otherwise
# drop the inherited override.
record_daemon_env() {
  local recordings="$1" bind="$2" home="${3:-}" adapters="${4:-}"
  printf '%s\n' "IRRLICHT_RECORDINGS_DIR=$recordings"
  printf '%s\n' "IRRLICHT_BIND_ADDR=$bind"
  printf '%s\n' "IRRLICHT_PERMISSION_MODE=grant-all"
  printf '%s\n' "IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1"
  [[ -n "$home" ]] && printf '%s\n' "IRRLICHT_HOME=$home"
  if [[ -n "$adapters" ]]; then
    printf '%s\n' "IRRLICHT_RECORD_ADAPTERS=$(record_adapter_names "$adapters")"
  fi
  [[ -n "${IRRLICHT_READY_SESSION_TTL:-}" ]] && printf '%s\n' "IRRLICHT_READY_SESSION_TTL=$IRRLICHT_READY_SESSION_TTL"
  return 0
}

# spawn_record_daemon <daemon-bin> <staging-dir> <bind-addr> [<irrlicht-home>]
# [<adapters>] snapshots the shared agent config, starts the daemon, arms the
# EXIT trap, and waits for its socket. adapters (comma-separated) narrows
# grant-all's auto-grant to those adapters (#1769) — see record_daemon_env.
# Returns non-zero (after reporting to stderr) if the socket never appears,
# so the caller can add its own failure bookkeeping — run-cell-multi.sh
# writes an ERROR run-manifest — before exiting.
spawn_record_daemon() {
  local daemon_bin="$1" staging="$2" bind="$3" home="${4:-}" adapters="${5:-}"

  RECORD_DAEMON_STAGING="$staging"
  RECORD_DAEMON_SOCK="$(record_daemon_sock "$home")"
  record_daemon_require_bindable_sock "$RECORD_DAEMON_SOCK" || return 1
  record_daemon_refuse_live_sock "$RECORD_DAEMON_SOCK" || return 1
  # Only after both socket guards: a run that must not start must not have
  # removed anything either.
  if [[ "${RECORD_DAEMON_WIPE_STATE_STORES:-0}" == "1" ]]; then
    record_daemon_wipe_state_stores "$home" || return 1
  fi

  # Save the shared agent config the daemon is about to rewrite (see
  # lib/managed-file-snapshot.sh); the shutdown hands it back. WHICH files those
  # are is asked of the daemon binary itself, so the set follows the adapters
  # that actually install hooks (#1357). Refuse to start if the backup dir can't
  # be created. The snapshot owns that directory — it creates it and reports its
  # own failure — so there is one gate here, not two: a recording daemon we
  # cannot undo must never be spawned in the first place.
  if ! snapshot_managed_files "$staging/managed-file-backup" "$daemon_bin"; then
    echo "cannot snapshot the shared agent config; refusing to spawn the recording daemon" >&2
    return 1
  fi

  # Desktop Local requires a post-install state derived from the same Apply
  # closures as the real daemon. Build it from the baseline before the daemon
  # can write the user's files. A failed oracle leaves the snapshot active and
  # strict cleanup fails closed.
  if [[ "${MANAGED_FILE_ORACLE_REQUIRED:-0}" == "1" ]]; then
    if [[ ! -x "${MANAGED_FILE_ORACLE_BIN:-}" ]]; then
      echo "managed-file-snapshot: strict Desktop oracle binary is not executable" >&2
      return 1
    fi
    prepare_managed_file_oracle "$MANAGED_FILE_ORACLE_BIN" "$bind" "$adapters" || return 1
  fi

  # Report-only, never gating (issue #1748): an agent CLI's own store that an
  # Apply is known to write but that the snapshot above deliberately does not
  # protect — see warn_advisory_files' own doc for why.
  warn_advisory_files "$daemon_bin"

  # Read the env into an array so a value containing spaces (e.g. an
  # IRRLICHT_HOME path with a space) stays one word — an unquoted
  # ${home:+VAR="$home"} would word-split on it.
  local daemon_env=() kv
  while IFS= read -r kv; do daemon_env+=("$kv"); done \
    < <(record_daemon_env "$staging/recordings" "$bind" "$home" "$adapters")

  # Arm cleanup before fork. The child waits on a private start gate and cannot
  # exec the daemon until the parent stores its exact $!. If the parent exits
  # in that gap, the orphan wrapper reaches its bounded deadline and exits
  # without touching shared config.
  RECORD_DAEMON_TRAP_ARMED=1
  [[ -n "$RECORD_DAEMON_EXIT_HANDLER" ]] || trap stop_record_daemon EXIT
  RECORD_DAEMON_START_GATE="$staging/.daemon-start-gate"
  rm -f "$RECORD_DAEMON_START_GATE" "$staging/.daemon-start-aborted"
  (
    local _
    for _ in $(seq 1 "${RECORD_DAEMON_START_GATE_TICKS:-80}"); do
      if [[ -e "$RECORD_DAEMON_START_GATE" ]]; then
        exec env "${daemon_env[@]}" "$daemon_bin" --record
      fi
      sleep "${RECORD_DAEMON_START_GATE_TICK_S:-0.025}"
    done
    : > "$staging/.daemon-start-aborted"
    echo "daemon start gate deadline expired before parent ownership" >&2
    exit 70
  ) >"$staging/daemon.log" 2>&1 &
  if ! record_daemon_after_fork; then
    return 1
  fi
  RECORD_DAEMON_PID=$!
  : > "$RECORD_DAEMON_START_GATE" || return 1
  echo "daemon started (pid $RECORD_DAEMON_PID, bind=$bind${home:+, home=$home})"

  wait_for_record_daemon
}

# wait_for_record_daemon polls for the unix socket, which signals the daemon is
# ready to accept connections.
wait_for_record_daemon() {
  local _
  for _ in $(seq 1 "${RECORD_DAEMON_SOCK_TICKS:-40}"); do
    [[ -S "$RECORD_DAEMON_SOCK" ]] && return 0
    sleep "${RECORD_DAEMON_POLL_TICK_S:-0.25}"
  done
  echo "daemon socket never appeared: $RECORD_DAEMON_SOCK" >&2
  return 1
}

# signal_record_daemon <signal-name> <grace-ticks> sends the signal and polls for
# the daemon to go. 0 if it died within the grace, 1 if it outlived it.
signal_record_daemon() {
  local sig="$1" ticks="$2" _
  kill -"$sig" "$RECORD_DAEMON_PID" 2>/dev/null || true
  for _ in $(seq 1 "$ticks"); do
    kill -0 "$RECORD_DAEMON_PID" 2>/dev/null || return 0
    sleep "${RECORD_DAEMON_POLL_TICK_S:-0.5}"
  done
  return 1
}

# kill_record_daemon escalates INT -> TERM -> KILL, giving the recorder time to
# flush between each, and records which signal ended it in <staging>/daemon.shutdown.
# A daemon that is already gone (or was never spawned) leaves "unknown" there,
# matching what the pre-extraction scripts wrote.
kill_record_daemon() {
  [[ -n "$RECORD_DAEMON_STAGING" ]] || return 0
  local reason="unknown" kill_rc=0
  if [[ -n "$RECORD_DAEMON_PID" ]] && kill -0 "$RECORD_DAEMON_PID" 2>/dev/null; then
    if signal_record_daemon INT "${RECORD_DAEMON_INT_TICKS:-12}"; then
      reason="sigint"
    elif signal_record_daemon TERM "${RECORD_DAEMON_TERM_TICKS:-6}"; then
      reason="sigterm"
    else
      reason="sigkill"
      if ! signal_record_daemon KILL "${RECORD_DAEMON_KILL_TICKS:-6}"; then
        echo "recording daemon PID $RECORD_DAEMON_PID survived the SIGKILL observation deadline" >&2
        kill_rc=1
      fi
    fi
  fi
  if [[ "$kill_rc" -eq 0 && -n "$RECORD_DAEMON_PID" ]]; then
    wait "$RECORD_DAEMON_PID" 2>/dev/null || true
  fi
  echo "$reason" > "$RECORD_DAEMON_STAGING/daemon.shutdown"
  return "$kill_rc"
}

# stop_record_daemon is the whole teardown: drain the daemon, hand the user's
# agent config back, and disarm the EXIT trap spawn_record_daemon armed. Owning
# both halves of that trap is the point — a caller that had to remember its own
# `trap - EXIT` would be back to a contract split across two files, which is the
# shape of duplication this lib exists to remove. Callers just call it; running
# as the trap itself, the disarm is a harmless no-op.
stop_record_daemon() {
  if ! kill_record_daemon; then
    echo "recording daemon death is unverified; refusing managed-file restore" >&2
    record_daemon_disarm_exit_trap
    return 1
  fi
  [[ -n "$RECORD_DAEMON_START_GATE" ]] && rm -f "$RECORD_DAEMON_START_GATE"
  local restore_rc=0
  restore_managed_files || restore_rc=$?
  RECORD_DAEMON_START_GATE=""
  record_daemon_disarm_exit_trap
  return "$restore_rc"
}

# record_daemon_disarm_exit_trap — the disarm half of the hand-over in the
# header: clear this lib's own trap, or, when a handler owns the trap, leave it
# armed and only mark the daemon's teardown as done.
record_daemon_disarm_exit_trap() {
  # shellcheck disable=SC2034  # read by lib/run-bundle.sh's run_bundle_on_exit, sourced beside this lib
  RECORD_DAEMON_TRAP_ARMED=0
  [[ -n "$RECORD_DAEMON_EXIT_HANDLER" ]] || trap - EXIT
  return 0
}
