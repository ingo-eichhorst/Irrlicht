#!/usr/bin/env bash
# app-server_test.sh — a run stops the codex background server it started, and
# never one that was there before it (#2233). The servers here are real processes
# whose argv has the shape measured on codex 0.179.0; `codex` is a stub.
# session-versions.sh is covered at the end.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=app-server.sh
source "$HERE/app-server.sh"
command -v jq >/dev/null || { echo "FAIL: jq is required" >&2; exit 1; }
TMP="$(mktemp -d)" || exit 1
STARTED=()
cleanup() { local p; for p in ${STARTED[@]+"${STARTED[@]}"}; do kill -KILL "$p" 2>/dev/null; done; rm -rf "$TMP"; }
trap cleanup EXIT

fails=0
check() { # <what> <want> <got>
  if [[ "$2" == "$3" ]]; then printf '  PASS: %s\n' "$1"; else
    printf 'FAIL: %s: got %q, want %q\n' "$1" "$3" "$2" >&2; fails=$((fails + 1)); fi
}
alive() { local s; s="$(ps -o stat= -p "$1" 2>/dev/null)" && [[ "$s" != Z* ]] && echo alive || echo gone; }

# fake <home> <pid-file name> <argv...>: a process with that argv, named by the
# home's pid file. FAKE_TRAP=1 makes it ignore TERM. Sets FAKE_PID.
fake() {
  local home="$1" name="$2" bin; shift 2
  bin="$home/packages/app-server-daemon/releases/0.179.0/bin"
  mkdir -p "$home/app-server-daemon" "$bin"
  # exec'd by path, so the script's argv is what ps shows.
  printf '#!/bin/bash\n[[ -n "${FAKE_TRAP:-}" ]] && trap "" TERM\necho up > "$FAKE_UP"\nwhile :; do sleep 0.1; done\n' > "$bin/codex"
  chmod +x "$bin/codex"
  FAKE_UP="$home/up.$name" "$bin/codex" "$@" >/dev/null 2>&1 &
  FAKE_PID=$!; disown "$FAKE_PID"; STARTED+=("$FAKE_PID")
  local start=$SECONDS
  until [[ -s "$home/up.$name" ]]; do
    (( SECONDS - start < 10 )) || { echo "FAIL: the fake server did not start in 10s" >&2; exit 1; }
    sleep 0.05
  done
  printf '{"pid":%s,"processStartTime":"x"}' "$FAKE_PID" > "$home/app-server-daemon/$name.pid"
}
SERVER=(app-server --listen unix:// --managed-daemon)
UPDATER=(app-server daemon pid-update-loop)

echo "== a run's own server and updater are stopped =="
H="$TMP/own"; mkdir -p "$H"
codex_server_note "$H" 2>/dev/null
fake "$H" daemon "${SERVER[@]}"; S=$FAKE_PID
fake "$H" daemon-updater "${UPDATER[@]}"; U=$FAKE_PID
check "both are found, the updater first" "$U $S" "$(codex_server_pids "$H" | paste -sd' ' -)"
check "the run's own server may be killed" "no" "$(codex_server_is_foreign "$S" && echo yes || echo no)"
codex_stop_own_server 10 2>/dev/null; check "stopping succeeds" "0" "$?"
check "the server is gone" "gone" "$(alive "$S")"
check "the updater is gone" "gone" "$(alive "$U")"

echo "== one that ignores TERM is killed =="
H="$TMP/stubborn"; mkdir -p "$H"
codex_server_note "$H" 2>/dev/null
FAKE_TRAP=1 fake "$H" daemon "${SERVER[@]}"; S=$FAKE_PID
codex_stop_own_server 2 2>/dev/null; check "stopping succeeds" "0" "$?"
check "the server is gone" "gone" "$(alive "$S")"

echo "== one that cannot be stopped is reported =="
H="$TMP/stuck"; mkdir -p "$H"
codex_server_note "$H" 2>/dev/null
fake "$H" daemon "${SERVER[@]}"; S=$FAKE_PID
err="$( { kill() { return 0; }; codex_stop_own_server 1; echo "rc=$?"; } 2>&1)"
check "with exit 1" "rc=1" "$(tail -n1 <<<"$err")"
check "by PID" "yes" "$(grep -q "FAILED to stop.*$S" <<<"$err" && echo yes || echo no)"

echo "== a server that was there before the run is left alone =="
H="$TMP/foreign"; mkdir -p "$H"
fake "$H" daemon "${SERVER[@]}"; S=$FAKE_PID
fake "$H" daemon-updater "${UPDATER[@]}"; U=$FAKE_PID
codex_server_note "$H" 2>/dev/null
codex_stop_own_server 2 2>/dev/null; check "nothing to do" "0" "$?"
check "the server still runs" "alive" "$(alive "$S")"
check "the updater still runs" "alive" "$(alive "$U")"
check "it is named foreign" "yes" "$(codex_server_is_foreign "$S" && echo yes || echo no)"
# The updater is printed first: a reader that stops at the first match must not
# turn "yes" into "no" under pipefail.
check "so is its updater, every time" "0" \
  "$(n=0; for _ in 1 2 3 4 5 6 7 8 9 10; do codex_server_is_foreign "$U" || n=$((n + 1)); done; echo "$n")"
check "another process is not" "no" "$(codex_server_is_foreign $$ && echo yes || echo no)"

echo "== the run's own version is selected as the server =="
mkdir -p "$TMP/bin" "$TMP/user/.codex"
cat > "$TMP/bin/codex" <<'STUB'
#!/bin/bash
if [[ "$*" == "app-server daemon --help" ]]; then
  printf 'Commands:\n  stop     Stop\n'; [[ -n "${STUB_OLD:-}" ]] || printf '  update   Update the daemon package\n'
  sleep 0.1; printf 'Options:\n' || exit 1   # a reader that left early shows here
  exit 0
fi
echo "$CODEX_HOME: $*" >> "$STUB_LOG"
[[ -z "${STUB_FAIL:-}" ]] || { echo "no package"; exit 1; }
STUB
chmod +x "$TMP/bin/codex"
# selected <home>: what codex was asked to do, for a run that starts in home.
selected() (
  export PATH="$TMP/bin:$PATH" HOME="$TMP/user" STUB_LOG="$TMP/stub.log"; : > "$STUB_LOG"
  codex_server_note "$1" 2>/dev/null; codex_server_use_cli 2>"$TMP/stub.err"; echo "rc=$? $(cat "$STUB_LOG")"
)
H="$TMP/pin"; mkdir -p "$H"
check "in a test home" "rc=0 $H: app-server daemon update --from-cli --yes" "$(selected "$H")"
check "a failure is reported and does not end the run" "rc=0 yes" \
  "$(export STUB_FAIL=1; selected "$H" | cut -d' ' -f1 | tr '\n' ' '; grep -q 'WARNING.*no package' "$TMP/stub.err" && echo yes)"
check "never in the operator's own home" "rc=0 " "$(selected "$TMP/user/.codex")"
check "never beside a server from before the run" "rc=0 " "$(selected "$TMP/foreign")"
check "not for a codex without the command (0.147.0)" "rc=0 " "$(export STUB_OLD=1; selected "$H")"

echo "== a stale pid file names no server =="
H="$TMP/stale"; mkdir -p "$H/app-server-daemon"
printf '{"pid":%s}' $$ > "$H/app-server-daemon/daemon.pid"   # a live PID, reused by this test
check "a reused PID" "" "$(codex_server_pids "$H")"
printf 'not json' > "$H/app-server-daemon/daemon.pid"
check "an unreadable file" "" "$(codex_server_pids "$H")"
check "a home that never had a server (0.147.0)" "" "$(codex_server_pids "$TMP/none")"

echo "== session-versions.sh reads who wrote the sessions =="
sv() { bash "$HERE/session-versions.sh" "$@" 2>/dev/null; }
meta() { printf '{"type":"session_meta","payload":{"id":"x","cli_version":"%s"}}\n{"type":"event_msg","payload":{"cli_version":"9.9.9"}}\n' "$1"; }
meta 0.180.0 > "$TMP/one"; check "one session" "0.180.0" "$(sv "$TMP/one")"
{ meta 0.180.0; meta 0.179.0; meta 0.180.0; } > "$TMP/three"
check "several sessions, each version once" "0.179.0 0.180.0" "$(sv "$TMP/three" | paste -sd' ' -)"
printf '{"type":"session_meta","payload":{"id":"x"}}\n' > "$TMP/noversion"
check "a header without a version" "unknown" "$(sv "$TMP/noversion")"
printf '{"type":"event_msg","payload":{}}\n' > "$TMP/nometa"
sv "$TMP/nometa" >/dev/null; check "no header fails" "1" "$?"
printf 'garbage\n' > "$TMP/garbage"
sv "$TMP/garbage" >/dev/null; check "an unparsable transcript fails" "1" "$?"
sv "$TMP/absent" >/dev/null; check "an absent transcript fails" "2" "$?"

if [[ $fails -gt 0 ]]; then echo "app-server_test: $fails FAILED"; exit 1; fi
echo "app-server_test: ALL PASS"
