#!/usr/bin/env bash
# spawn-record-daemon_test.sh — unit tests for spawn-record-daemon.sh. Plain
# bash, no framework. Run directly or via scripts/smoke-test.sh.
#
# The lib is sourced (not run as a subprocess) so the tests drive its functions
# directly. The shutdown ladder is exercised against a fake `kill` that shadows
# the builtin and models a daemon which ignores a given set of signals: what the
# ladder owns is the ESCALATION DECISION — which signal it sends next, how long
# it waits, and which reason it records — not the kernel's signal delivery. A
# shadowed kill makes that deterministic and instant; driving it with real
# background processes instead made the outcome depend on bash's
# ignore-SIGINT-in-async-jobs rule, which is not what is under test.
#
# The last case is the one that matters most: it asserts neither run-cell.sh nor
# run-cell-multi.sh has grown its own copy of the lifecycle back. That
# duplication is the actual defect of #1214 — #1178's config snapshot landed
# in one script only, and the other would still have exited leaving the
# user's agent config repointed at a dead port.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPTS_DIR="$(cd "$DIR/.." && pwd)"
# shellcheck source-path=SCRIPTDIR
# shellcheck source=spawn-record-daemon.sh
source "$DIR/spawn-record-daemon.sh"

# A SHORT scratch root, deliberately. $HOME feeds record_daemon_sock's
# production branch, and the daemon binds that path: mktemp's default root on
# macOS is long enough that every case would trip the AF_UNIX length guard
# below instead of reaching the behaviour it grades.
TMP="$(mktemp -d /tmp/irr-srd.XXXXXX)"
trap 'rm -rf "$TMP"' EXIT

# Floor under every case: $HOME feeds record_daemon_sock's production branch and
# managed-file-snapshot's file list, so point it somewhere harmless before the
# first case runs — a test must never reach the developer's real
# ~/.claude/settings.json (#1212).
HOME="$TMP/nohome"

# Assertion label reused by every shutdown-ladder case below.
SHUTDOWN_REASON="shutdown reason"

fails=0
pass() { local label="$1"; echo "  PASS: $label"; return 0; }
fail() {
  local label="$1" expected="$2" got="$3"
  echo "  FAIL: $label — expected [$expected] got [$got]"
  fails=$((fails + 1))
  return 0
}
assert_eq() {
  local label="$1" expected="$2" actual="$3"
  [[ "$expected" == "$actual" ]] && pass "$label" || fail "$label" "$expected" "$actual"
  return 0
}

# Spend no real time in the grace periods; the tick COUNTS stay >1 so the
# escalation still has to poll its way through each rung.
#
# All four are read by the SOURCED library, not by this file:
# spawn-record-daemon.sh sleeps on POLL_TICK_S (139, 152) and bounds each rung
# with SOCK_TICKS (137), INT_TICKS (165) and TERM_TICKS (167). The linter does
# not follow a source through a variable path, so it cannot see the consumer —
# hence one scoped disable per knob (a directive covers only the next command).
# shellcheck disable=SC2034
RECORD_DAEMON_POLL_TICK_S=0
# shellcheck disable=SC2034
RECORD_DAEMON_INT_TICKS=3
# shellcheck disable=SC2034
RECORD_DAEMON_TERM_TICKS=3
# shellcheck disable=SC2034
RECORD_DAEMON_SOCK_TICKS=3

# fresh_staging gives a case its own staging dir and clears the lib's state.
#
# shellcheck disable=SC2034  # RECORD_DAEMON_PID / _STAGING are the LIBRARY's
# state (declared at spawn-record-daemon.sh 36/38, read at 149/162/174) —
# seeding them is how a case puts the lib into the state it wants to grade.
fresh_staging() {
  local name="$1"
  STAGING="$TMP/$name"
  mkdir -p "$STAGING/recordings"
  RECORD_DAEMON_PID=""
  RECORD_DAEMON_SOCK=""
  RECORD_DAEMON_STAGING="$STAGING"
  return 0
}

# fake_daemon <ignored-signals...> models a running daemon that survives the
# named signals. It shadows the `kill` builtin for the ladder cases: -0 answers
# the liveness probe, and a delivered signal kills the fake unless it is in the
# ignore list (SIGKILL can never be ignored, as in the kernel). SIGNALS_SENT
# records the escalation order.
# shellcheck disable=SC2034  # RECORD_DAEMON_PID is the library's state, read
# by its `kill -"$sig" "$RECORD_DAEMON_PID"` at spawn-record-daemon.sh:149 —
# which is exactly the call the shadowed `kill` below intercepts.
fake_daemon() {
  FAKE_IGNORES=" $* "
  FAKE_ALIVE=1
  SIGNALS_SENT=""
  RECORD_DAEMON_PID=4242
  kill() {
    local arg="$1" sig
    case "$arg" in
      -0)  [[ "$FAKE_ALIVE" == "1" ]] && return 0 || return 1 ;;
      -*)  sig="${arg#-}"
           SIGNALS_SENT+="${SIGNALS_SENT:+,}$sig"
           if [[ "$sig" == "KILL" || "$FAKE_IGNORES" != *" $sig "* ]]; then FAKE_ALIVE=0; fi
           return 0 ;;
      # Not a flag, so not a liveness probe or a signal — nothing the ladder is
      # asserted on. Accept it the way the real builtin would.
      *) ;;
    esac
    return 0
  }
}

echo "== the socket path follows coexist isolation =="
assert_eq "coexist home owns the socket" "/tmp/onboard/irrlichd.sock" "$(record_daemon_sock /tmp/onboard)"
assert_eq "no home means the production layout" "$HOME/.local/share/irrlicht/irrlichd.sock" "$(record_daemon_sock "")"

echo "== the daemon env always carries the four recording knobs =="
# IRRLICHT_ALLOW_SHARED_CONFIG_WRITES is asserted here, not merely allowed:
# without it a grant-all daemon refuses every hook install (#1449) and the rig
# records fixtures with no hook-delivered observations at all — which looks like
# an adapter that cannot report state rather than a rig that was refused.
unset IRRLICHT_READY_SESSION_TTL
assert_eq "production env" \
  "IRRLICHT_RECORDINGS_DIR=/s/recordings
IRRLICHT_BIND_ADDR=127.0.0.1:7837
IRRLICHT_PERMISSION_MODE=grant-all
IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "")"

echo "== coexist adds IRRLICHT_HOME, and only then =="
assert_eq "coexist env" \
  "IRRLICHT_RECORDINGS_DIR=/s/recordings
IRRLICHT_BIND_ADDR=127.0.0.1:7838
IRRLICHT_PERMISSION_MODE=grant-all
IRRLICHT_ALLOW_SHARED_CONFIG_WRITES=1
IRRLICHT_HOME=/tmp/onboard" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7838 /tmp/onboard)"

echo "== a home containing spaces stays a single env entry =="
entries=0
while IFS= read -r _; do entries=$((entries + 1)); done \
  < <(record_daemon_env "/s/recordings" "127.0.0.1:7838" "/tmp/my onboard home")
assert_eq "five entries, not six" "5" "$entries"

echo "== naming adapters forwards IRRLICHT_RECORD_ADAPTERS, absent otherwise =="
# #1769: naming the adapter(s) this call is recording narrows PermissionService's
# grant-all auto-grant to them, so a cell recording e.g. mistral-vibe no longer
# auto-grants (and Applies) every OTHER adapter's hook installer too.
assert_eq "adapters forwarded" "IRRLICHT_RECORD_ADAPTERS=mistral-vibe" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" mistral-vibe | grep RECORD_ADAPTERS)"
assert_eq "comma-joined pair forwarded verbatim" "IRRLICHT_RECORD_ADAPTERS=hermes,kiro-cli" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" hermes,kiro-cli | grep RECORD_ADAPTERS)"
assert_eq "absent when no adapters given" "" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" | grep RECORD_ADAPTERS)"

echo "== the claudecode SLUG is translated to the daemon's hyphenated identity =="
# claudecode is the one adapter whose replaydata/rig-CLI slug ("claudecode")
# differs from its daemon agent.Identity.Name ("claude-code") — see
# shard.go's SlugForAdapter for the same divergence in the opposite direction.
# Forwarding the slug unmodified would feed PermissionService.Start's
# exact-string recordAdapters lookup a name that never matches claudecode's
# OWN identity, silently scoping claudecode itself OUT of its own recording
# (caught in review, not by an earlier version of this test).
assert_eq "bare claudecode slug -> claude-code" "IRRLICHT_RECORD_ADAPTERS=claude-code" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" claudecode | grep RECORD_ADAPTERS)"
assert_eq "claudecode translated inside a comma-joined pair" "IRRLICHT_RECORD_ADAPTERS=claude-code,kiro-cli" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" claudecode,kiro-cli | grep RECORD_ADAPTERS)"
assert_eq "claudecode translated as the SECOND half of a pair too" "IRRLICHT_RECORD_ADAPTERS=kiro-cli,claude-code" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" kiro-cli,claudecode | grep RECORD_ADAPTERS)"
assert_eq "an adapter whose slug already matches its identity passes through" "IRRLICHT_RECORD_ADAPTERS=codex" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" codex | grep RECORD_ADAPTERS)"

echo "== every column whose directory is not its adapter's name is translated (#2109) =="
# The same exact-string lookup scopes out opencode's OWN hooks grant when the
# opencode-v2 column (OpenCode 2.x, routed to the opencode adapter) is recorded
# under its slug: no plugin is written, and the recording comes back hookless
# and healthy-looking. deepseek-harness → dsh is the same divergence, which this
# shell copy had never carried (shard.DaemonAdapterForSlug is the Go original;
# TestShellSlugMapMatchesTheGoMap keeps the two equal).
assert_eq "bare opencode-v2 slug -> opencode" "IRRLICHT_RECORD_ADAPTERS=opencode" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" opencode-v2 | grep RECORD_ADAPTERS)"
assert_eq "opencode-v2 translated as the second half of a pair" "IRRLICHT_RECORD_ADAPTERS=codex,opencode" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" codex,opencode-v2 | grep RECORD_ADAPTERS)"
assert_eq "bare deepseek-harness slug -> dsh" "IRRLICHT_RECORD_ADAPTERS=dsh" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" deepseek-harness | grep RECORD_ADAPTERS)"

echo "== a caller-set ready-session TTL is forwarded, absent otherwise =="
# shellcheck disable=SC2034  # not read by this file: it is set so
# record_daemon_env picks it out of the ENVIRONMENT and forwards it, which is
# the assertion two lines down. The daemon is the eventual consumer
# (core/domain/config/config.go:168).
IRRLICHT_READY_SESSION_TTL=45s
assert_eq "TTL forwarded" "IRRLICHT_READY_SESSION_TTL=45s" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" | grep READY_SESSION_TTL)"
unset IRRLICHT_READY_SESSION_TTL
assert_eq "TTL absent" "" \
  "$(record_daemon_env /s/recordings 127.0.0.1:7837 "" | grep READY_SESSION_TTL)"

echo "== a daemon that honors SIGINT ends at sigint =="
fresh_staging sigint
fake_daemon
kill_record_daemon
assert_eq "$SHUTDOWN_REASON" "sigint" "$(cat "$STAGING/daemon.shutdown")"
assert_eq "no escalation past INT" "INT" "$SIGNALS_SENT"

echo "== a daemon deaf to SIGINT escalates to SIGTERM =="
fresh_staging sigterm
fake_daemon INT
kill_record_daemon
assert_eq "$SHUTDOWN_REASON" "sigterm" "$(cat "$STAGING/daemon.shutdown")"
assert_eq "escalation order" "INT,TERM" "$SIGNALS_SENT"

echo "== a daemon deaf to both escalates to SIGKILL =="
fresh_staging sigkill
fake_daemon INT TERM
kill_record_daemon
assert_eq "$SHUTDOWN_REASON" "sigkill" "$(cat "$STAGING/daemon.shutdown")"
assert_eq "escalation order" "INT,TERM,KILL" "$SIGNALS_SENT"

echo "== SIGKILL death and reaping are observed on a real child =="
fresh_staging real_sigkill
unset -f kill
REAL_DAEMON="$STAGING/ignore-int-term"
REAL_READY="$STAGING/ready"
cat > "$REAL_DAEMON" <<EOF
#!/usr/bin/env bash
trap '' INT TERM
: > "$REAL_READY"
while :; do sleep 0.05; done
EOF
chmod +x "$REAL_DAEMON"
"$REAL_DAEMON" &
RECORD_DAEMON_PID=$!
# Same rule: the ladder below grades a child that is actually running, so a
# child that never got there must fail the case rather than silently change
# what is being measured.
ready=missing
for _ in $(seq 1 500); do
  [[ -e "$REAL_READY" ]] && { ready=present; break; }
  sleep 0.01
done
assert_eq "the real child signalled ready before the ladder" "present" "$ready"
RECORD_DAEMON_POLL_TICK_S=0.01
RECORD_DAEMON_INT_TICKS=2
RECORD_DAEMON_TERM_TICKS=2
# shellcheck disable=SC2034  # not read by this file: the SOURCED kill_record_daemon
#                               reads the KILL grace budget.
RECORD_DAEMON_KILL_TICKS=20
kill_record_daemon
rc=$?
assert_eq "real child shutdown succeeds" "0" "$rc"
assert_eq "$SHUTDOWN_REASON" "sigkill" "$(cat "$STAGING/daemon.shutdown")"
if kill -0 "$RECORD_DAEMON_PID" 2>/dev/null; then got=alive; else got=dead; fi
assert_eq "real child is dead after the observed KILL" "dead" "$got"
if grep -qx "$RECORD_DAEMON_PID" <<<"$(jobs -pr)"; then got=unreaped; else got=reaped; fi
assert_eq "real child is reaped" "reaped" "$got"
# shellcheck disable=SC2034  # not read by this file: these restore the SOURCED
#                               spawn-record-daemon.sh timing state after the real-child fixture.
RECORD_DAEMON_POLL_TICK_S=0
# shellcheck disable=SC2034  # see above — a directive covers only the next line
RECORD_DAEMON_INT_TICKS=3
# shellcheck disable=SC2034  # see above
RECORD_DAEMON_TERM_TICKS=3
unset RECORD_DAEMON_KILL_TICKS

echo "== a daemon that never started records 'unknown' and still returns 0 =="
fresh_staging nodaemon
unset -f kill    # back to the real builtin: there is no fake process to probe
kill_record_daemon
rc=$?
assert_eq "returns 0" "0" "$rc"
assert_eq "$SHUTDOWN_REASON" "unknown" "$(cat "$STAGING/daemon.shutdown")"

echo "== a child cannot exec before the parent stores its exact PID =="
fresh_staging fork_boundary
unset -f kill
HOME="$TMP/fork-boundary-home"
CODEX_HOME="$TMP/fork-boundary-codex"
mkdir -p "$HOME/.claude" "$CODEX_HOME"
printf 'baseline\n' > "$HOME/.claude/settings.json"
FORK_DAEMON="$STAGING/irrlichd"
FORK_MARKER="$STAGING/daemon-execed"
cat > "$FORK_DAEMON" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  --print-managed-files)
    printf '%s\n' "$HOME/.claude/settings.json" "$CODEX_HOME/hooks.json"
    exit 0
    ;;
  --print-advisory-files)
    exit 0
    ;;
esac
: > "$FORK_MARKER"
exit 0
EOF
chmod +x "$FORK_DAEMON"
original_after_fork="$(declare -f record_daemon_after_fork)"
record_daemon_after_fork() {
  stop_record_daemon
  return 1
}
# shellcheck disable=SC2034  # not read by this file: the SOURCED spawn_record_daemon
#                               reads the start-gate budget.
RECORD_DAEMON_START_GATE_TICKS=3
# shellcheck disable=SC2034  # see above — a directive covers only the next line
RECORD_DAEMON_START_GATE_TICK_S=0.01
spawn_record_daemon "$FORK_DAEMON" "$STAGING" 127.0.0.1:7838 "" 2>/dev/null
rc=$?
eval "$original_after_fork"
unset RECORD_DAEMON_START_GATE_TICKS RECORD_DAEMON_START_GATE_TICK_S
# Wait for the orphan wrapper to REACH its abort, and assert that it did.
# Without this assertion the case concluded "never execed" from an absence it
# had not established it could observe: a slower machine, or a larger
# START_GATE_TICKS, leaves the wrapper still sleeping when the poll expires and
# $FORK_MARKER is absent for that reason instead of the one under test.
aborted=missing
for _ in $(seq 1 500); do
  [[ -e "$STAGING/.daemon-start-aborted" ]] && { aborted=present; break; }
  sleep 0.01
done
assert_eq "the orphan wrapper reached its abort" "present" "$aborted"
assert_eq "simulated EXIT at fork boundary refuses spawn" "1" "$rc"
[[ -e "$FORK_MARKER" ]] && got=execed || got=blocked
assert_eq "orphan wrapper never execs daemon" "blocked" "$got"
assert_eq "empty-PID cleanup restores safely" "baseline" "$(cat "$HOME/.claude/settings.json")"
trap 'rm -rf "$TMP"' EXIT
HOME="$TMP/nohome"

echo "== the teardown hands the shared agent config back =="
fresh_staging restore
mkdir -p "$TMP/restore-home/.claude"
HOME="$TMP/restore-home"
CODEX_HOME="$TMP/restore-codex"
mkdir -p "$CODEX_HOME"
printf '{"hooks":{"Stop":"localhost:7837"}}\n' > "$HOME/.claude/settings.json"
# The snapshot asks the daemon binary which files to protect (#1357), so stand
# one in that declares the shipped pair.
FAKE_DAEMON="$STAGING/irrlichd"
printf '%s\n%s\n' "$HOME/.claude/settings.json" "$CODEX_HOME/hooks.json" > "$STAGING/managed-files"
printf '#!/usr/bin/env bash\ncat %q\n' "$STAGING/managed-files" > "$FAKE_DAEMON"
chmod +x "$FAKE_DAEMON"
snapshot_managed_files "$STAGING/managed-file-backup" "$FAKE_DAEMON"
printf '{"hooks":{"Stop":"localhost:7838"}}\n' > "$HOME/.claude/settings.json"   # daemon repoints it
stop_record_daemon
assert_eq "settings.json restored" '{"hooks":{"Stop":"localhost:7837"}}' "$(cat "$HOME/.claude/settings.json")"
# The teardown owns BOTH halves of the trap spawn_record_daemon arms, so callers
# never write `trap` themselves. That also clears this file's own EXIT trap —
# re-arm it so $TMP is still cleaned up.
assert_eq "EXIT trap disarmed" "" "$(trap -p EXIT)"
trap 'rm -rf "$TMP"' EXIT
HOME="$TMP/nohome"

echo "== teardown refuses to overwrite a post-install concurrent change =="
fresh_staging concurrent_restore
mkdir -p "$TMP/concurrent-home/.claude"
HOME="$TMP/concurrent-home"
CODEX_HOME="$TMP/concurrent-codex"
mkdir -p "$CODEX_HOME"
printf '{"hooks":{"Stop":"before"}}\n' > "$HOME/.claude/settings.json"
FAKE_DAEMON="$STAGING/irrlichd"
printf '%s\n%s\n' "$HOME/.claude/settings.json" "$CODEX_HOME/hooks.json" > "$STAGING/managed-files"
printf '#!/usr/bin/env bash\ncat %q\n' "$STAGING/managed-files" > "$FAKE_DAEMON"
chmod +x "$FAKE_DAEMON"
snapshot_managed_files "$STAGING/managed-file-backup" "$FAKE_DAEMON"
printf '{"hooks":{"Stop":"expected-daemon"}}\n' > "$HOME/.claude/settings.json"
seal_managed_files
printf '{"hooks":{"Stop":"external-edit"}}\n' > "$HOME/.claude/settings.json"
restore_err="$(stop_record_daemon 2>&1)"
restore_rc=$?
assert_eq "stop returns the restore refusal" "1" "$restore_rc"
assert_eq "external bytes stay in place" '{"hooks":{"Stop":"external-edit"}}' "$(cat "$HOME/.claude/settings.json")"
case "$restore_err" in
  *"refusing to overwrite concurrent change"*) got=yes ;;
  *) got=no ;;
esac
assert_eq "the refusal names the concurrent change" "yes" "$got"
trap 'rm -rf "$TMP"' EXIT
HOME="$TMP/nohome"

echo "== an unwritable backup dir refuses to start the daemon =="
# A snapshot that cannot save the user's config must stop the run before the
# grant-all daemon has rewritten anything — there would be nothing to hand back.
fresh_staging unwritable
# shellcheck disable=SC2034  # managed-file-snapshot.sh's own state (declared
# at its line 44); clearing it here is what makes this case a FRESH snapshot
# rather than a second one over a spent handle.
MANAGED_FILE_BACKUP_DIR=""   # the case above left a spent snapshot behind
: > "$TMP/unwritable/managed-file-backup"   # a FILE where the dir must go
err="$(spawn_record_daemon /nonexistent/irrlichd "$TMP/unwritable" 127.0.0.1:7838 "" 2>&1)"
rc=$?
assert_eq "returns non-zero" "1" "$rc"
[[ "$err" == *"cannot create the backup dir"* ]] && got=yes || got=no
assert_eq "says why" "yes" "$got"
[[ -f "$TMP/unwritable/daemon.log" ]] && got=spawned || got=none
assert_eq "nothing was spawned" "none" "$got"

echo "== a snapshot that cannot complete refuses to start the daemon =="
# The rung ABOVE this one (an uncreatable backup dir) exits at the mkdir gate
# and never reaches the snapshot, so without this case nothing distinguishes the
# two: deleting the snapshot guard entirely left the whole suite green. Give it
# a perfectly writable staging dir and a daemon that cannot answer
# --print-managed-files, and nothing may be spawned.
fresh_staging nosnapshot
BAD_DAEMON="$STAGING/irrlichd"
printf '#!/usr/bin/env bash\nexit 1\n' > "$BAD_DAEMON"
chmod +x "$BAD_DAEMON"
err="$(spawn_record_daemon "$BAD_DAEMON" "$STAGING" 127.0.0.1:7838 "" 2>&1)"
rc=$?
assert_eq "returns non-zero" "1" "$rc"
[[ "$err" == *"refusing to spawn the recording daemon"* ]] && got=yes || got=no
assert_eq "says why" "yes" "$got"
[[ -f "$STAGING/daemon.log" ]] && got=spawned || got=none
assert_eq "nothing was spawned" "none" "$got"

echo "== waiting on a socket that never appears fails loudly =="
fresh_staging nosock
RECORD_DAEMON_SOCK="$STAGING/irrlichd.sock"
err="$(wait_for_record_daemon 2>&1)"
rc=$?
assert_eq "returns non-zero" "1" "$rc"
assert_eq "names the socket" "daemon socket never appeared: $STAGING/irrlichd.sock" "$err"

echo "== waiting succeeds once the socket is bound =="
fresh_staging withsock
RECORD_DAEMON_SOCK="$STAGING/irrlichd.sock"
if command -v python3 >/dev/null 2>&1; then
  python3 -c 'import socket,sys; s=socket.socket(socket.AF_UNIX); s.bind(sys.argv[1])' "$RECORD_DAEMON_SOCK"
  wait_for_record_daemon
  assert_eq "returns 0" "0" "$?"
else
  echo "  SKIP: python3 not available to bind a unix socket"
fi

echo "== the lifecycle has exactly one owner (#1214) =="
# The defect this lib exists to prevent is a SECOND copy of the lifecycle
# growing back in a caller. Each rung of the lifecycle has a fingerprint: a
# signal sent to a process (the shutdown ladder), `snapshot_managed_files` (the
# config snapshot), and an `IRRLICHT_RECORDINGS_DIR=` assignment (the env
# assembly). All three belong to the lib alone; a caller may only ask for the
# lifecycle by name. The signal pattern covers the spellings a re-implementation
# would plausibly use — `kill -INT`, `kill -s INT`, `kill -2` — rather than only
# the literal text that leaked last time.
SIGNAL_RE='kill +-(s +)?(INT|TERM|KILL|2|15|9)'
for script in run-cell.sh run-cell-multi.sh; do
  path="$SCRIPTS_DIR/$script"
  assert_eq "$script delegates to the lib" "yes" \
    "$(grep -q 'spawn_record_daemon' "$path" && echo yes || echo no)"
  assert_eq "$script signals no process of its own" "0" \
    "$(grep -cE "$SIGNAL_RE" "$path" | tr -d ' ')"
  assert_eq "$script has no managed-file snapshot of its own" "0" \
    "$(grep -c 'snapshot_managed_files' "$path" | tr -d ' ')"
  assert_eq "$script assembles no daemon env of its own" "0" \
    "$(grep -c 'IRRLICHT_RECORDINGS_DIR=' "$path" | tr -d ' ')"
done

echo "== strict Desktop oracle runs between snapshot and daemon spawn =="
# MUTATION fixture: all three operations must stay in this order. Moving the
# oracle after the real daemon starts recreates the pre-seal ownership gap.
spawn_body="$(declare -f spawn_record_daemon)"
snapshot_line="$(awk '/if ! snapshot_managed_files/{print NR; exit}' <<<"$spawn_body")"
oracle_line="$(awk '/prepare_managed_file_oracle/{print NR; exit}' <<<"$spawn_body")"
daemon_line="$(awk '/env .*daemon_bin.*--record/{print NR; exit}' <<<"$spawn_body")"
trap_line="$(awk '/trap stop_record_daemon EXIT/{print NR; exit}' <<<"$spawn_body")"
if [[ -n "$snapshot_line" && -n "$oracle_line" && -n "$trap_line" && -n "$daemon_line" &&
  "$snapshot_line" -lt "$oracle_line" && "$oracle_line" -lt "$trap_line" && "$trap_line" -lt "$daemon_line" ]]; then
  got="ordered"
else
  got="missing-or-reordered"
fi
assert_eq "snapshot -> oracle -> cleanup trap -> daemon" "ordered" "$got"
if grep -Fq 'MANAGED_FILE_ORACLE_REQUIRED=1' "$SCRIPTS_DIR/run-cell.sh" &&
  grep -Fq 'MANAGED_FILE_ORACLE_BIN="$IRRLICHT_DESKTOP_DRIVER_BIN"' "$SCRIPTS_DIR/run-cell.sh"; then
  got="wired"
else
  got="missing"
fi
assert_eq "desktop-local enables the built oracle" "wired" "$got"

echo "== a failing teardown is recorded, not silently fatal =="
# stop_record_daemon returns non-zero for two CORRECT refusals: unverified
# daemon death, and a managed-file restore that refused. Both rigs run under
# `set -e`, where a bare call aborts the script on the spot — so the one run
# that leaves the operator's agent config modified would be the one run with no
# run-manifest.json, which classify-failure.sh then grades `unknown`.
#
# First the mechanism, so the structural assertions below have something to
# stand on: a bare failing call under errexit really does skip what follows.
teardown_probe() {
  local style="$1"
  bash -c '
    set -euo pipefail
    stop_record_daemon() { return 1; }
    write_error_manifest() { echo "manifest"; }
    if [[ "$1" == bare ]]; then
      stop_record_daemon
    else
      rc=0; stop_record_daemon || rc=$?
      [[ "$rc" -ne 0 ]] && write_error_manifest
    fi
    exit 0
  ' _ "$style" 2>/dev/null
}
assert_eq "a bare failing teardown writes no manifest" "" "$(teardown_probe bare)"
assert_eq "a captured failing teardown writes one" "manifest" "$(teardown_probe capture)"

# Now the rigs. A bare `stop_record_daemon` statement is the defect; the code
# it must write is the one classify-failure.sh has an arm for.
for rig in run-cell.sh run-cell-multi.sh; do
  if grep -Eq '^[[:space:]]*stop_record_daemon([[:space:]]*#.*)?$' "$SCRIPTS_DIR/$rig"; then
    got="bare"
  else
    got="captured"
  fi
  assert_eq "$rig captures the teardown status" "captured" "$got"
  if grep -Fq 'stop_record_daemon || TEARDOWN_RC=$?' "$SCRIPTS_DIR/$rig" &&
    grep -Fq 'write_error_manifest "managed_file_restore_failed"' "$SCRIPTS_DIR/$rig"; then
    got="reported"
  else
    got="unreported"
  fi
  assert_eq "$rig reports a failed teardown in its manifest" "reported" "$got"
done
if grep -Fq 'managed_file_restore_failed)' "$SCRIPTS_DIR/lib/classify-failure.sh"; then
  got="classified"
else
  got="unclassified"
fi
assert_eq "the failed-teardown code has a classifier arm" "classified" "$got"

echo "== the daemon socket path must fit AF_UNIX's sun_path =="
# MUTATION fixture for the guard added with the Desktop profile. macOS copies a
# bind path into a 104-byte sun_path INCLUDING the terminator, so 103 binds and
# 104 does not (measured). Over the limit irrlichd exit(1)s inside
# setupUnixSocket, which used to reach this script only as the generic
# "daemon socket never appeared" ten seconds later, with the managed-file
# snapshot already taken. Disconnect the guard and these four go red.
home_for_sock_len() {
  local want="$1" suffix="/irrlichd.sock" base="$TMP/L" pad
  pad=$(( want - ${#base} - ${#suffix} ))
  (( pad >= 0 )) || return 1
  printf '%s%s\n' "$base" "$(printf 'x%.0s' $(seq 1 "$pad"))"
}
if fitting_home="$(home_for_sock_len "$RECORD_DAEMON_SOCK_MAX")"; then
  record_daemon_require_bindable_sock "$(record_daemon_sock "$fitting_home")"
  assert_eq "a socket path at the limit is accepted" "0" "$?"
else
  # The check cannot run from this $TMP. That is a failure, not a pass.
  fail "a socket path at the limit is accepted" "a buildable path" "TMP too long: $TMP"
fi
over_home="$(home_for_sock_len $(( RECORD_DAEMON_SOCK_MAX + 1 )))"
record_daemon_require_bindable_sock "$(record_daemon_sock "$over_home")" 2>/dev/null
assert_eq "one byte over the limit refuses" "1" "$?"

fresh_staging sockguard
rc=0
spawn_record_daemon "$TMP/never-executed" "$STAGING" 127.0.0.1:7838 "$over_home" \
  2>"$TMP/sockguard.err" || rc=$?
assert_eq "an unbindable socket path refuses the spawn" "1" "$rc"
[[ -e "$STAGING/managed-file-backup" ]] && got=touched || got=untouched
assert_eq "the refusal lands before the managed-file snapshot" "untouched" "$got"
if grep -q "over the $RECORD_DAEMON_SOCK_MAX-byte AF_UNIX limit" "$TMP/sockguard.err"; then
  got=named
else
  got=silent
fi
assert_eq "the refusal names the limit" "named" "$got"

echo "== a daemon already answering on this home's socket refuses the spawn (#2109) =="
# A python3 stand-in answers HTTP on a unix socket the way irrlichd does. The
# opencode-v2 column's home is the OpenCode sandbox's own, which a sandbox QA
# daemon also uses; a second daemon there would split the run's hooks.
# Shaped like every home the wipe accepts (<HOME>/.local/share/irrlicht), so
# the kept ledger below is the live-socket guard's doing and not the wipe's
# own shape refusal.
LIVE_HOME="$TMP/live/.local/share/irrlicht"; mkdir -p "$LIVE_HOME"
python3 -I -c '
import os, sys, socket
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        self.send_response(200); self.send_header("content-length", "2"); self.end_headers(); self.wfile.write(b"{}")
class S(HTTPServer):
    address_family = socket.AF_UNIX
    def server_bind(self):
        self.socket.bind(self.server_address)
    def get_request(self):
        req, _ = self.socket.accept(); return req, ("local", 0)
S(sys.argv[1], H).serve_forever()
' "$LIVE_HOME/irrlichd.sock" &
LIVE_PID=$!
waited=0
until [[ -S "$LIVE_HOME/irrlichd.sock" ]] || (( waited >= 100 )); do sleep 0.1; waited=$((waited + 1)); done
fresh_staging livesock
mkdir -p "$LIVE_HOME/sessions"; : > "$LIVE_HOME/sessions/ledger.json"
rc=0
RECORD_DAEMON_WIPE_STATE_STORES=1 spawn_record_daemon "$TMP/never-executed" "$STAGING" 127.0.0.1:7838 "$LIVE_HOME" 2>"$TMP/livesock.err" || rc=$?
assert_eq "a live daemon on the home's socket refuses the spawn" "1" "$rc"
[[ -e "$STAGING/managed-file-backup" ]] && got=touched || got=untouched
assert_eq "the refusal lands before the managed-file snapshot" "untouched" "$got"
[[ -e "$LIVE_HOME/sessions/ledger.json" ]] && got=kept || got=wiped
assert_eq "…and before the state-store wipe: the live daemon's stores are kept" "kept" "$got"
grep -q "already answers on $LIVE_HOME/irrlichd.sock" "$TMP/livesock.err" && got=named || got=silent
assert_eq "the refusal names the socket" "named" "$got"
kill "$LIVE_PID" 2>/dev/null; wait "$LIVE_PID" 2>/dev/null
# The server is gone but its socket FILE stays: a stale socket is not a daemon.
[[ -S "$LIVE_HOME/irrlichd.sock" ]] && got=present || got=absent
assert_eq "the stand-in left a stale socket file behind (the case below needs one)" "present" "$got"
record_daemon_refuse_live_sock "$LIVE_HOME/irrlichd.sock" 2>/dev/null
assert_eq "a stale socket nobody answers on is not refused" "0" "$?"

echo "== the opencode-v2 state-store wipe removes exactly the three stores (#2109) =="
WIPE_HOME="$TMP/wipe/.local/share/irrlicht"
mkdir -p "$WIPE_HOME/instances" "$WIPE_HOME/sessions" "$WIPE_HOME/cost" "$WIPE_HOME/logs"
: > "$WIPE_HOME/instances/ses_old.json"; : > "$WIPE_HOME/permissions.json"; : > "$WIPE_HOME/irrlichd.addr"
record_daemon_wipe_state_stores "$WIPE_HOME" >/dev/null
left=0; for d in instances sessions cost; do [[ -e "$WIPE_HOME/$d" ]] && left=$((left + 1)); done
assert_eq "instances/ sessions/ cost/ are gone" "0" "$left"
assert_eq "everything else stays" "irrlichd.addr logs permissions.json" "$(ls "$WIPE_HOME" | tr '\n' ' ' | sed 's/ $//')"
record_daemon_wipe_state_stores "relative/home" 2>/dev/null
assert_eq "a relative home is refused" "1" "$?"
# The production daemon's own home holds its session ledgers in sessions/; an
# opencode-v2 run against a 2.x service under the operator's HOME would name
# exactly that directory as IRRLICHT_ONBOARD_HOME (#2109 review finding 1).
PROD_HOME="$HOME/.local/share/irrlicht"
mkdir -p "$PROD_HOME/sessions"; : > "$PROD_HOME/sessions/ledger.json"
out="$(record_daemon_wipe_state_stores "$PROD_HOME" 2>&1)"
assert_eq "the production default home is refused" "1" "$?"
[[ -e "$PROD_HOME/sessions/ledger.json" ]] && got=kept || got=wiped
assert_eq "…and its session ledgers are kept" "kept" "$got"
case "$out" in *"PRODUCTION daemon's home"*) got=named ;; *) got=silent ;; esac
assert_eq "…and the refusal says why" "named" "$got"

echo "== the wipe refuses any home that is not <HOME>/.local/share/irrlicht (#2109 review F1) =="
# IRRLICHT_ONBOARD_HOME is typed by hand (prerequisites.md), and the wipe runs
# inside spawn, BEFORE the driver's beacon preflight could notice a wrong home.
# A typo naming a HOME-shaped directory would rm -rf that directory's own
# sessions/ cost/ instances/. Each case below plants decoys there and requires
# the refusal AND their survival.
decoy_home() { # <dir>: a directory holding decoy copies of the three store names
  mkdir -p "$1/sessions" "$1/cost" "$1/instances"
  : > "$1/sessions/decoy"; : > "$1/cost/decoy"; : > "$1/instances/decoy"
}
decoys_left() { local n=0 d; for d in sessions cost instances; do [[ -e "$1/$d/decoy" ]] && n=$((n + 1)); done; echo "$n"; }
TYPO_HOME="$TMP/typohome"; decoy_home "$TYPO_HOME"
out="$(record_daemon_wipe_state_stores "$TYPO_HOME" 2>&1)"
assert_eq "a HOME-like dir (IRRLICHT_ONBOARD_HOME=\$HOME) is refused" "1" "$?"
assert_eq "…and its decoy sessions/ cost/ instances/ survive" "3" "$(decoys_left "$TYPO_HOME")"
case "$out" in *"does not end in /.local/share/irrlicht"*) got=named ;; *) got=silent ;; esac
assert_eq "…and the refusal names the shape it wanted" "named" "$got"
decoy_home "$TYPO_HOME"   # re-planted: the spawn case must not lean on the one above
fresh_staging typohome
rc=0
RECORD_DAEMON_WIPE_STATE_STORES=1 spawn_record_daemon "$TMP/never-executed" "$STAGING" 127.0.0.1:7838 "$TYPO_HOME" 2>/dev/null || rc=$?
assert_eq "spawn with that home refuses" "1" "$rc"
assert_eq "…and the decoys survive the spawn too" "3" "$(decoys_left "$TYPO_HOME")"
[[ -e "$STAGING/managed-file-backup" ]] && got=touched || got=untouched
assert_eq "…which refuses before the managed-file snapshot" "untouched" "$got"
for other in "$TMP/elsewhere/share/irrlicht" "$TMP/elsewhere/.local/share/irrlicht-qa"; do
  decoy_home "$other"
  record_daemon_wipe_state_stores "$other" >/dev/null 2>&1
  assert_eq "a home not ending in /.local/share/irrlicht is refused (${other#"$TMP"/})" "1" "$?"
  assert_eq "…and its decoys survive" "3" "$(decoys_left "$other")"
done
# The name is right, but it is a symlink: what would be removed is the
# target's stores, and the target is not an irrlicht home.
LINK_TARGET="$TMP/linktarget"; decoy_home "$LINK_TARGET"
LINK_HOME="$TMP/linked/.local/share/irrlicht"; mkdir -p "$(dirname "$LINK_HOME")"
ln -s "$LINK_TARGET" "$LINK_HOME"
record_daemon_wipe_state_stores "$LINK_HOME" >/dev/null 2>&1
assert_eq "a correctly named symlink to a non-irrlicht dir is refused" "1" "$?"
assert_eq "…and the target's decoys survive" "3" "$(decoys_left "$LINK_TARGET")"
grep -Fq 'RECORD_DAEMON_WIPE_STATE_STORES=1' "$SCRIPTS_DIR/run-cell.sh" && got=wired || got=unwired
assert_eq "run-cell.sh asks spawn to wipe for an opencode-v2 cell" "wired" "$got"

echo "== an inherited RECORD_DAEMON_WIPE_STATE_STORES never arms the wipe (#2109, PR #2117 review) =="
# The flag is a caller's per-run decision, set AFTER sourcing this lib
# (run-cell.sh, for an opencode-v2 cell). Exported from an operator's shell it
# would otherwise arm the wipe for every spawn — any column, run-cell-multi
# included — so sourcing the lib must disarm it.
got="$(RECORD_DAEMON_WIPE_STATE_STORES=1 bash -c 'source "$1/spawn-record-daemon.sh"; printf %s "${RECORD_DAEMON_WIPE_STATE_STORES:-unset}"' _ "$DIR")"
assert_eq "sourcing the lib disarms an exported wipe flag" "0" "$got"

# The desktop-local profile is the caller that used to trip this. Its daemon
# home must be short enough to bind on any clone, including a linked worktree.
# shellcheck source=desktop-profile.sh
source "$DIR/desktop-profile.sh"
desktop_home="$(desktop_daemon_home "$SCRIPTS_DIR/../../..")"
desktop_sock="$(record_daemon_sock "$desktop_home")"
record_daemon_require_bindable_sock "$desktop_sock"
assert_eq "desktop-local's own daemon home binds ($desktop_sock)" "0" "$?"
if grep -Fq 'desktop_daemon_home "$REPO_ROOT"' "$SCRIPTS_DIR/run-cell.sh" &&
  ! grep -Fq 'IRRLICHT_ONBOARD_HOME="$STAGING/irrlicht-home"' "$SCRIPTS_DIR/run-cell.sh"; then
  got="short"
else
  got="clone-relative"
fi
assert_eq "run-cell.sh uses the short desktop daemon home" "short" "$got"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "spawn-record-daemon_test: ALL PASS"
  exit 0
fi
echo "spawn-record-daemon_test: $fails FAILURE(S)" >&2
exit 1
