#!/usr/bin/env bash
# run-cell-bundle_test.sh — every exit of run-cell.sh and run-cell-multi.sh
# leaves a durable run bundle outside the worktree (#2223).
#
# This is the first test that runs a rig WHOLE. Everything else in this
# directory extracts a block or greps one, and that is exactly how the defect
# this file covers survived: the bundle copy and the fallback verdict live in an
# EXIT handler, and a handler is only proven by exiting through it. So each case
# runs the REAL runner and its REAL libs, copied out of this worktree into a
# throwaway git repo, against stubs for the five things that would otherwise
# reach the host:
#
#   precheck.sh   — replaced in the copied tree: the real one runs `go build`
#                   and refuses on a dirty tree. The stub writes the same
#                   precheck.json fields (cli_bin, cli_version, ver_field).
#   irrlichd      — a stub at .build/refresh/bin/irrlichd. --print-managed-files
#                   names a file in a FAKE $HOME, --record binds a unix socket
#                   with python3, overwrites that FAKE file (standing in for a
#                   hook install, so "handed back" is observable), writes its
#                   pid to $IRRLICHT_HOME/stub-daemon.pid and exits 0 on
#                   SIGINT. Nothing touches a real agent config. It also
#                   serves IRRLICHT_BIND_ADDR (a free port per rig) for the
#                   runners' every-run observers (#2225): GET /api/v1/sessions
#                   lists no session, /api/v1/sessions/stream is a websocket
#                   that opens and sends nothing, anything else is a 404. The
#                   capture itself is the REAL script under the host's node.
#   driver.sh     — a stub headless driver: it writes the staging contract and
#                   a one-event recording that names its transcript.
#   curate / replay — stubs; STUB_REPLAY_MODE=fail makes replay write no
#                   report, which is run-cell.sh's `replay_one … || exit 1`.
#   the agent CLI — `claude` / `codex` on a stub PATH, printing a version that
#                   DIFFERS from precheck's, so agent_cli_version_end proves it
#                   was re-read rather than copied from the start value.
#
# The bundle root is IRRLICHT_ONBOARD_RUNS_DIR under $TMP in every case, and
# HOME is a fake: nothing here writes to the real ~/.local/state.
#
# The cases cover each window the EXIT handler has to survive (the lib's own
# `trap - EXIT` is what left the replay window unguarded before #2223):
#   prespawn — spawn_record_daemon refuses before arming its teardown
#   armed    — the daemon is armed and the socket never appears
#   replay   — after the explicit stop_record_daemon (the triage's red-first)
#   clean    — the STAGED path
#   multi    — run-cell-multi.sh, through its own write_error_manifest
#   mock     — a cell with a .mock block, the runner TERMed mid-drive: the
#              handler tears the mock down through run_bundle_add_teardown
#              (start_recipe_mock's trap composition, review of #2223 F5)
#   deadpipe — the runner's stdout reader goes away while the daemon is armed
#              (`run-cell.sh … | head`); under bash 5.3 a default SIGPIPE
#              killed the runner without its EXIT trap (review of PR #2242)
#   multiterm — run-cell-multi.sh TERMed while its drivers run: the handler
#              stops the websocket capture before the daemon (#2225)
#   timeout  — a driver that calls timeout(1), as five real ones do, on a PATH
#              that may have none: stock macOS ships none (#2233)
# RUN_BUNDLE_E2E_ONLY=<case> runs one case (the mutation rows use it).

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPTS_DIR="$(cd "$DIR/.." && pwd)"
REAL_REPO="$(cd "$SCRIPTS_DIR/../../.." && pwd)"

# Every one of these is load-bearing for the harness, so a missing one is a
# refusal, never a skip that would read as a pass.
for tool in jq git python3 node; do
  command -v "$tool" >/dev/null || { echo "run-cell-bundle_test: $tool is required" >&2; exit 2; }
done
# Both runners refuse, before any spawn, a node that cannot run the websocket
# capture (#2225). Under such a node every case would end at that refusal and
# fail for it rather than for what the case tests, so refuse here instead,
# naming the cause, as daemon-visibility_test.sh does.
node "$REAL_REPO/replaydata/_lib/drive/capture-session-updates.mjs" --preflight >/dev/null 2>&1 || {
  echo "run-cell-bundle_test: $(node --version 2>/dev/null) cannot run the websocket capture (it needs Node 22 or later) — every case would end at the runners' refusal" >&2
  exit 2
}
# The subjects run under the `bash` on PATH, which is what a maintainer's Mac with
# Homebrew first on PATH runs (5.x) — or /bin/bash 3.2. Say which, so a log
# shows what it proves.
echo "run-cell-bundle_test: subjects run under bash $(bash -c 'printf %s "$BASH_VERSION"') ($(command -v bash))"

# Short on purpose: the stub daemon binds $IRRLICHT_ONBOARD_HOME/irrlichd.sock,
# and macOS caps a unix socket path at 103 bytes.
TMP="$(mktemp -d /tmp/irr-rb.XXXXXX)"
trap 'rm -rf "$TMP"' EXIT

ONLY="${RUN_BUNDLE_E2E_ONLY:-}"
fails=0
ran=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() { [[ "$2" == "$3" ]] && pass "$1" || fail "$1" "$2" "$3"; return 0; }
assert_match() {   # <label> <regex> <value>
  [[ "$3" =~ $2 ]] && pass "$1" || fail "$1" "/$2/" "$3"
  return 0
}
want() { [[ -z "$ONLY" || "$ONLY" == "$1" ]] && { ran=$((ran + 1)); return 0; }; return 1; }
# free_port — a loopback port nothing holds right now. The stub daemon binds it
# as the rig's daemon address, so no case reaches a daemon someone else runs.
free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }

# --- the fake repo -----------------------------------------------------------

STUB_BIN="$TMP/bin"
mkdir -p "$STUB_BIN"
cat > "$STUB_BIN/claude" <<'EOF'
#!/usr/bin/env bash
[[ "${1:-}" == "--version" ]] && { echo "9.9.10 (Claude Code)"; exit 0; }
exit 1
EOF
cat > "$STUB_BIN/codex" <<'EOF'
#!/usr/bin/env bash
[[ "${1:-}" == "--version" ]] && { echo "codex-cli 1.2.4"; exit 0; }
exit 1
EOF
# A stub `go`: run-cell.sh builds a cell's mock with `go build -o <bin> <pkg>`.
# The "binary" it lays down is a loopback TCP listener that logs one REQ line
# per connection and exits on TERM, which is all start_recipe_mock needs.
cat > "$STUB_BIN/go" <<'EOF'
#!/usr/bin/env bash
[[ "${1:-}" == build && "${2:-}" == -o ]] || { echo "stub go: only 'build -o <bin> <pkg>'" >&2; exit 2; }
cat > "$3" <<'MOCK'
#!/usr/bin/env bash
addr=""; while [[ $# -gt 0 ]]; do case "$1" in --addr) addr="$2"; shift 2 ;; *) shift ;; esac; done
exec python3 -c '
import signal, socket, sys
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen(4)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
print("stub mock listening", flush=True)
while True:
    c, _ = s.accept(); print("REQ", flush=True); c.close()
' "${addr##*:}"
MOCK
chmod +x "$3"
EOF
chmod +x "$STUB_BIN/claude" "$STUB_BIN/codex" "$STUB_BIN/go"

# make_repo <dir> — a git repo holding copies of THIS worktree's rig scripts,
# so a mutation applied to the real file (tools/mutate.sh) is what runs here.
make_repo() {
  local r="$1" f
  mkdir -p "$r/tools/onboarding-factory/scripts/lib" "$r/replaydata/_lib" \
    "$r/replaydata/agents" "$r/.build/refresh/bin"
  cp "$SCRIPTS_DIR/run-cell.sh" "$SCRIPTS_DIR/run-cell-multi.sh" "$r/tools/onboarding-factory/scripts/"
  for f in "$SCRIPTS_DIR"/lib/*.sh; do
    case "$f" in *_test.sh) continue ;; *) ;; esac  # a library
    cp "$f" "$r/tools/onboarding-factory/scripts/lib/"
  done
  if [[ -d "$SCRIPTS_DIR/lib/timeout-fallback" ]]; then
    cp -R "$SCRIPTS_DIR/lib/timeout-fallback" "$r/tools/onboarding-factory/scripts/lib/"
  fi
  cp "$REAL_REPO/replaydata/_lib/assert-staging-path.sh" "$r/replaydata/_lib/"
  # daemon-visibility.sh (#2225) sources the drive lib's daemon.sh, which runs
  # the websocket capture script: both real, against the stub daemon below.
  mkdir -p "$r/replaydata/_lib/drive"
  cp "$REAL_REPO/replaydata/_lib/drive/daemon.sh" \
    "$REAL_REPO/replaydata/_lib/drive/capture-session-updates.mjs" "$r/replaydata/_lib/drive/"
  # tmux-teardown-check.sh sources tools/lib/await-gone.sh by relative path.
  mkdir -p "$r/tools/lib"
  cp "$REAL_REPO/tools/lib/await-gone.sh" "$r/tools/lib/"
  # The price snapshot the replay step starts from (lib/replay-prices.sh).
  mkdir -p "$r/tools/onboarding-factory/cmd/replay/testdata"
  cp "$REAL_REPO/tools/onboarding-factory/cmd/replay/testdata/model-capacity-cache.json" "$r/tools/onboarding-factory/cmd/replay/testdata/"

  cat > "$r/tools/onboarding-factory/scripts/precheck.sh" <<'EOF'
#!/usr/bin/env bash
# Stub precheck: the real one builds irrlichd + replay and would overwrite the
# stubs below. It writes the fields the rig reads from precheck.json.
case "$1" in
  claudecode) bin=claude; field=1; ver=9.9.9 ;;
  codex)      bin=codex;  field=2; ver=1.2.3 ;;
  *) echo "stub precheck: unknown adapter $1" >&2; exit 1 ;;
esac
[[ -n "${PRECHECK_JSON_OUT:-}" ]] && jq -nc --arg a "$1" --arg b "$bin" --arg v "$ver" --arg f "$field" \
  '{adapter: $a, cli_bin: $b, cli_version: $v, ver_field: $f, min_version: "", daemon_version: "stub"}' \
  > "$PRECHECK_JSON_OUT"
echo "precheck (stub): OK $1"
EOF

  cat > "$r/tools/curate-lifecycle-fixture.sh" <<'EOF'
#!/usr/bin/env bash
# Stub curate: lay down the two staged fixture files from the raw inputs.
[[ "$1" == "-d" ]] || { echo "stub curate: want -d" >&2; exit 2; }
dest="$2"; rec="$3"; tr="$5"; ad="$6"; folder="$7"
mkdir -p "$dest/$ad/scenarios/$folder"
cp "$tr" "$dest/$ad/scenarios/$folder/transcript.jsonl"
cp "$rec" "$dest/$ad/scenarios/$folder/events.jsonl"
EOF

  cat > "$r/.build/refresh/bin/replay" <<'EOF'
#!/usr/bin/env bash
# Stub replay: --quiet --out <report> <transcript>. fail = write no report.
out=""; while [[ $# -gt 0 ]]; do case "$1" in --out) out="$2"; shift 2 ;; *) shift ;; esac; done
[[ "${STUB_REPLAY_MODE:-ok}" == "fail" ]] && exit 1
printf '{"stub": true}\n' > "$out"
EOF

  cat > "$r/.build/refresh/bin/irrlichd" <<'EOF'
#!/usr/bin/env bash
case "${1:-}" in
  --print-managed-files)
    [[ "${STUB_DAEMON_MODE:-ok}" == "snapfail" ]] && { echo "stub: managed files unavailable" >&2; exit 1; }
    printf '%s\n' "$HOME/.claude/settings.json"; exit 0 ;;
  --print-advisory-files) exit 0 ;;
  --version) echo "irrlichd stub"; exit 0 ;;
  --record)
    # nosock: alive, but never ready — the "armed and failing" window.
    [[ "${STUB_DAEMON_MODE:-ok}" == "nosock" ]] && exec sleep 60
    exec python3 -c '
import base64, hashlib, os, signal, socket, sys, threading, time
os.makedirs(os.environ["IRRLICHT_HOME"], exist_ok=True)   # the real daemon creates its home
open(os.path.join(os.environ["IRRLICHT_HOME"], "stub-daemon.pid"), "w").write(str(os.getpid()))
# What a real daemon does to a managed file on start (a hook install), so a
# case can tell a config that was handed back from one that never changed.
open(os.path.join(os.environ["HOME"], ".claude", "settings.json"), "w").write("modified-by-stub-daemon\n")
# The daemon address first: the rig reads the unix socket below as "ready",
# so the address must already listen by then (#2225).
host, _, port = os.environ["IRRLICHT_BIND_ADDR"].rpartition(":")
http = socket.socket(); http.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
http.bind((host, int(port))); http.listen(8)
p = os.path.join(os.environ["IRRLICHT_HOME"], "irrlichd.sock")
s = socket.socket(socket.AF_UNIX); s.bind(p); s.listen(1)
def bye(*_):
    s.close(); os.unlink(p); sys.exit(0)
signal.signal(signal.SIGINT, bye); signal.signal(signal.SIGTERM, bye)
# The daemon address (#2225): no sessions, a websocket stream that opens and
# sends nothing, and a 404 for anything else (so the permissions check skips).
def serve(c):
    try:
        data = b""
        while b"\r\n\r\n" not in data:
            chunk = c.recv(4096)
            if not chunk:
                return
            data += chunk
        head = data.split(b"\r\n\r\n", 1)[0].decode("latin-1").split("\r\n")
        path = head[0].split(" ")[1].split("?")[0]
        hdr = dict((k.strip().lower(), v.strip()) for k, _, v in (h.partition(":") for h in head[1:]))
        if path == "/api/v1/sessions/stream" and hdr.get("upgrade", "").lower() == "websocket":
            key = hdr["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
            acc = base64.b64encode(hashlib.sha1(key.encode()).digest()).decode()
            c.sendall(("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
                       "Sec-WebSocket-Accept: " + acc + "\r\n\r\n").encode())
            while c.recv(4096):
                pass
        elif path == "/api/v1/sessions":
            body = b"{\"groups\":[]}"
            c.sendall(b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n"
                      + b"Content-Length: " + str(len(body)).encode() + b"\r\n\r\n" + body)
        else:
            c.sendall(b"HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
    except OSError:
        pass
    finally:
        c.close()
def accept_http():
    while True:
        c, _ = http.accept()
        threading.Thread(target=serve, args=(c,), daemon=True).start()
threading.Thread(target=accept_http, daemon=True).start()
print("stub daemon listening on", p, flush=True)
while True: time.sleep(0.05)
' ;;
esac
exit 1
EOF
  chmod +x "$r/tools/onboarding-factory/scripts/precheck.sh" "$r/tools/curate-lifecycle-fixture.sh" \
    "$r/.build/refresh/bin/replay" "$r/.build/refresh/bin/irrlichd"

  # One catalog row and one cell per adapter.
  cat > "$r/replaydata/agents/scenarios.json" <<'EOF'
{"meta": {"min_versions": {}},
 "scenarios": [
  {"name": "basic-turn", "id": "1.1", "description": "d", "acceptance_criteria": "a", "process": "p"},
  {"name": "pair-turn",  "id": "1.2", "description": "d", "acceptance_criteria": "a", "process": "p"},
  {"name": "script-turn", "id": "1.3", "description": "d", "acceptance_criteria": "a", "process": "p"}
 ]}
EOF
  mkdir -p "$r/replaydata/agents/claudecode/scenarios/1-1_basic-turn" \
    "$r/replaydata/agents/claudecode/scenarios/1-2_pair-turn" \
    "$r/replaydata/agents/codex/scenarios/1-2_pair-turn" \
    "$r/replaydata/agents/claudecode/scenarios/1-3_script-turn"
  if [[ -n "${MOCK_PORT:-}" ]]; then
    jq -nc --argjson port "$MOCK_PORT" '{scenario_id: "basic-turn", details: {recipe: {applicable: true,
      prompt: "say hi", timeout_seconds: 30,
      mock: {package: "./tools/onboarding-factory/recording/mock-stub", port: $port, request_log_pattern: "^REQ"}}}}' \
      > "$r/replaydata/agents/claudecode/scenarios/1-1_basic-turn/metadata.json"
  else
    printf '%s\n' '{"scenario_id": "basic-turn", "details": {"recipe": {"applicable": true, "prompt": "say hi", "timeout_seconds": 30}}}' \
      > "$r/replaydata/agents/claudecode/scenarios/1-1_basic-turn/metadata.json"
  fi
  printf '%s\n' '{"scenario_id": "pair-turn", "details": {"recipe": {"applicable": true, "partner_adapter": "codex", "script": [{"type": "send", "text": "hi"}], "timeout_seconds": 30}}}' \
    > "$r/replaydata/agents/claudecode/scenarios/1-2_pair-turn/metadata.json"
  printf '%s\n' '{"scenario_id": "pair-turn", "details": {"recipe": {"applicable": true, "script": [{"type": "send", "text": "hi"}], "timeout_seconds": 30}}}' \
    > "$r/replaydata/agents/codex/scenarios/1-2_pair-turn/metadata.json"
  # An interactive cell for run-cell.sh alone: its driver-interactive.sh runs no
  # tmux, so the runner prints its "tmux teardown:" line right after the driver,
  # with the daemon still armed — the write the deadpipe case aims at.
  printf '%s\n' '{"scenario_id": "script-turn", "details": {"recipe": {"applicable": true, "script": [{"type": "send", "text": "hi"}], "timeout_seconds": 30}}}' \
    > "$r/replaydata/agents/claudecode/scenarios/1-3_script-turn/metadata.json"

  cat > "$r/replaydata/agents/claudecode/driver.sh" <<'EOF'
#!/usr/bin/env bash
# Stub headless driver: <staging> <uuid> <timeout> <settings> <prompt>.
S="$1"; U="$2"
# term: the operator kills the runner mid-drive (this driver's parent is
# run-cell.sh: it is exec'd by the rig's pid-capturing `bash -c`).
if [[ "${STUB_DRIVER_MODE:-}" == term ]]; then
  kill -TERM "$PPID"
  exit 0
fi
# timeout: bound the agent the way the real headless drivers do.
if [[ "${STUB_DRIVER_MODE:-}" == timeout ]]; then
  timeout --signal=SIGINT --kill-after=10 "$3" sh -c 'exit 0'
  echo "$?" > "$S/timeout.rc"
fi
mkdir -p "$S/agent"
T="$S/agent/$U.jsonl"
printf '{"type":"user","text":"hi"}\n' > "$T"
printf '%s\n' "$T" > "$S/transcript.path"
printf '%s\n' "$U" > "$S/session.uuid"
printf 'ok\n' > "$S/driver.exit-reason"
printf '{"seq":1,"ts":"2026-12-16T00:00:00Z","adapter":"claude-code","kind":"transcript_new","transcript_path":"%s","session_id":"%s"}\n' \
  "$T" "$U" > "$S/recordings/20261216T000000-stub.jsonl"
EOF
  # The cross-adapter rig lints its drivers' case arms before precheck, so the
  # multi stubs carry a dispatcher for the recipe's one step type.
  for f in claudecode codex; do
    cat > "$r/replaydata/agents/$f/driver-interactive.sh" <<'EOF'
#!/usr/bin/env bash
STAGING="$1"
type=send
case "$type" in
  send) : ;;
esac
# term: the operator kills run-cell-multi.sh while its drivers run (it starts
# each driver with `&`, so this driver's parent is the runner). One adapter's
# driver sends it.
if [[ "${STUB_DRIVER_MODE:-}" == term && "$STAGING" == */claudecode ]]; then
  kill -TERM "$PPID"
  exit 0
fi
# deadpipe: note what the run looks like with the daemon up, tell the reader to
# go, and return only once it has, so the runner's next write is into a dead
# pipe. Bounded: a reader that never leaves is reported, not waited on.
if [[ "${STUB_DRIVER_MODE:-}" == deadpipe ]]; then
  dpid="$(cat "$IRRLICHT_ONBOARD_HOME/stub-daemon.pid" 2>/dev/null)"
  printf 'daemon=%s config=%s\n' "$([[ -n "$dpid" ]] && kill -0 "$dpid" 2>/dev/null && echo alive || echo dead)" \
    "$(cat "$HOME/.claude/settings.json" 2>/dev/null)" > "$STUB_DRIVER_SAW"
  : > "$STUB_DRIVER_STARTED"
  for _ in $(seq 1 400); do [[ -e "$STUB_DRIVER_GONE" ]] && break; sleep 0.05; done
fi
echo ok > "$STAGING/driver.exit-reason"
EOF
  done
  chmod +x "$r/replaydata/agents/claudecode/driver.sh" \
    "$r/replaydata/agents/claudecode/driver-interactive.sh" "$r/replaydata/agents/codex/driver-interactive.sh"

  printf '.build/\n' > "$r/.gitignore"
  git -C "$r" init -q
  git -C "$r" -c user.email=t@example.invalid -c user.name=t -c commit.gpgsign=false add -A
  git -C "$r" -c user.email=t@example.invalid -c user.name=t -c commit.gpgsign=false commit -qm fixture
}

# run_rig <case-dir> <runner> <args…> — run a rig in a fresh fake repo with the
# case's env; prints nothing, leaves rc in RIG_RC and output in <case>/out.log.
run_rig() {
  local c="$1" runner="$2"; shift 2
  make_repo "$c/repo"
  mkdir -p "$c/home/.claude" "$c/runs"
  printf 'baseline\n' > "$c/home/.claude/settings.json"
  ( cd "$c/repo" && env \
      HOME="$c/home" PATH="$STUB_BIN:$PATH" HERDR_SESSION=qa-none \
      IRRLICHT_ONBOARD_HOME="$c/h" IRRLICHT_ONBOARD_BIND_ADDR="127.0.0.1:$(free_port)" \
      IRRLICHT_ONBOARD_RUNS_DIR="$c/runs" \
      UNAPPLIED_GRANTS_WAIT_TICKS=1 UNAPPLIED_GRANTS_WAIT_TICK_S=0 \
      HOOK_INSTALL_WAIT_TICKS=1 HOOK_INSTALL_WAIT_TICK_S=0 \
      RECORD_DAEMON_POLL_TICK_S=0.05 RECORD_DAEMON_SOCK_TICKS=40 \
      RECORD_DAEMON_INT_TICKS=20 RECORD_DAEMON_TERM_TICKS=20 \
      "$@" bash "tools/onboarding-factory/scripts/$runner" "${RIG_ARGS[@]}" ) \
    > "$c/out.log" 2>&1
  RIG_RC=$?
}

# run_rig_dead_stdout <case-dir> <runner> <env…> — run_rig, with the runner's
# stdout piped into a reader that closes it once the stub driver has started
# (the driver then waits for the reader's "gone" marker before it returns).
# SIGPIPE is set to its DEFAULT disposition, as in a terminal: a harness that
# inherited IGNORE would hide the defect. stdout's lines up to the close land in
# out.log, stderr in err.log.
run_rig_dead_stdout() {
  local c="$1" runner="$2"; shift 2
  make_repo "$c/repo"
  mkdir -p "$c/home/.claude" "$c/runs"
  printf 'baseline\n' > "$c/home/.claude/settings.json"
  ( cd "$c/repo" && env \
      HOME="$c/home" PATH="$STUB_BIN:$PATH" HERDR_SESSION=qa-none \
      IRRLICHT_ONBOARD_HOME="$c/h" IRRLICHT_ONBOARD_BIND_ADDR="127.0.0.1:$(free_port)" \
      IRRLICHT_ONBOARD_RUNS_DIR="$c/runs" \
      UNAPPLIED_GRANTS_WAIT_TICKS=1 UNAPPLIED_GRANTS_WAIT_TICK_S=0 \
      HOOK_INSTALL_WAIT_TICKS=1 HOOK_INSTALL_WAIT_TICK_S=0 \
      RECORD_DAEMON_POLL_TICK_S=0.05 RECORD_DAEMON_SOCK_TICKS=40 \
      RECORD_DAEMON_INT_TICKS=20 RECORD_DAEMON_TERM_TICKS=20 \
      STUB_DRIVER_STARTED="$c/driver.started" STUB_DRIVER_GONE="$c/reader.gone" STUB_DRIVER_SAW="$c/driver.saw" \
      "$@" perl -e '$SIG{PIPE} = "DEFAULT"; exec @ARGV' \
      bash "tools/onboarding-factory/scripts/$runner" "${RIG_ARGS[@]}" ) 2> "$c/err.log" |
    {
      deadline=$((SECONDS + 60))
      while [[ ! -e "$c/driver.started" ]] && (( SECONDS < deadline )); do
        if IFS= read -r -t 1 line; then printf '%s\n' "$line" >> "$c/out.log"; else sleep 0.05; fi
      done
      exec <&-
      : > "$c/reader.gone"
    }
  RIG_RC=${PIPESTATUS[0]}
  cat "$c/err.log" >> "$c/out.log" 2>/dev/null
}

# the_bundle <case-dir> — the one bundle directory under the case's runs root.
the_bundle() {
  find "$1/runs" -mindepth 2 -maxdepth 2 -type d 2>/dev/null
}

mf() { jq -r "$2" "$1/run-manifest.json" 2>/dev/null || echo "<no manifest>"; }

# capture_stopped_first <case> <bundle> — the EXIT handler stopped the websocket
# capture before it drained the daemon (#2225). A capture still attached
# through the shutdown sees the stream fail and logs a websocket error that the
# run's own teardown caused; one stopped first logs none.
capture_stopped_first() {
  local log="$2/ui-capture.log"
  if [[ ! -f "$log" ]]; then
    fail "$1: the bundle holds ui-capture.log" "a file" "missing"
    return 0
  fi
  assert_eq "$1: the handler stopped the capture before the daemon (its log has no websocket error)" "" \
    "$(grep -h 'websocket error' "$log")"
}

# common_fields <label> <bundle> — the identity every bundle carries: run_id,
# started_at, ended_at and bundle_dir (a case that pins the exit status asserts
# exit_code itself).
common_fields() {
  local label="$1" b="$2"
  assert_match "$label: run_id is set" '^[0-9a-f-]{8,}$' "$(mf "$b" '.run_id // empty')"
  assert_match "$label: started_at is ISO-8601 UTC" '^20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$' "$(mf "$b" '.started_at // empty')"
  assert_match "$label: ended_at is ISO-8601 UTC" '^20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$' "$(mf "$b" '.ended_at // empty')"
  assert_eq "$label: bundle_dir names the bundle" "$b" "$(mf "$b" '.bundle_dir // empty')"
}

show_log_on_fail() {   # dump the rig's output once, if this case failed
  local before="$1" c="$2"
  [[ "$fails" -gt "$before" ]] || return 0
  echo "  --- $(basename "$c") rig output (rc=$RIG_RC) ---"
  sed 's/^/    | /' "$c/out.log" | tail -40
}

# --- replay: the triage's red-first --------------------------------------------
if want replay; then
  before=$fails
  echo "== replay fails after the explicit daemon stop: the bundle still lands =="
  c="$TMP/replay"; mkdir -p "$c"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_REPLAY_MODE=fail
  assert_eq "run-cell.sh exits 1" "1" "$RIG_RC"
  # The staging copy first: before #2223 this exit wrote no manifest at all.
  st="$(find "$c/repo/.build/refresh/claudecode" -mindepth 1 -maxdepth 1 -type d 2>/dev/null)"
  assert_eq "the STAGING dir now has a verdict too" "ERROR" "$(jq -r '.verdict // empty' "$st/run-manifest.json" 2>/dev/null || echo "<no manifest>")"
  b="$(the_bundle "$c")"
  assert_match "a bundle exists at <root>/claudecode/<folder>-<ts>" "/runs/claudecode/1-1_basic-turn-[0-9]{8}T[0-9]{6}$" "$b"
  if [[ -n "$b" ]]; then
    assert_eq "verdict is ERROR" "ERROR" "$(mf "$b" .verdict)"
    assert_eq "error names the missing verdict" "exited_without_verdict" "$(mf "$b" .error)"
    assert_match "failed_at names the replay line" 'replay_one .*\|\| exit 1' "$(mf "$b" '.failed_at.text // empty')"
    # Not line 1 dressed up as exact: bash 5.3 reports BASH_LINENO[0] = 1 in an
    # EXIT trap, and failed_at used to cite the shebang (review of PR #2242).
    assert_eq "failed_at says the line is the exit's own" "exit" "$(mf "$b" '.failed_at.line_kind // empty')"
    echo "  (failed_at.line_source: $(mf "$b" '.failed_at.line_source // empty'))"
    assert_eq "failed_at names run-cell.sh" "run-cell.sh" "$(mf "$b" '.failed_at.file // empty')"
    assert_eq "exit_code is the runner's" "1" "$(mf "$b" .exit_code)"
    common_fields "replay" "$b"
    assert_eq "agent_cli_version_start is precheck's" "9.9.9" "$(mf "$b" .agent_cli_version_start)"
    assert_eq "agent_cli_version_end is RE-READ at exit" "9.9.10" "$(mf "$b" .agent_cli_version_end)"
    assert_eq "daemon.shutdown survived the copy (the explicit stop's, not overwritten)" "sigint" "$(cat "$b/daemon.shutdown" 2>/dev/null)"
    for f in daemon.log driver.exit-reason precheck.json recordings/20261216T000000-stub.jsonl; do
      [[ -s "$b/$f" ]] && pass "bundle holds $f" || fail "bundle holds $f" "non-empty file" "missing"
    done
    [[ ! -e "$b/managed-file-backup" ]] && pass "bundle leaves out managed-file-backup (a copy of the user's agent config)" \
      || fail "bundle leaves out managed-file-backup" "absent" "present"
    assert_eq "the exclusion is recorded in the manifest" "managed-file-backup" "$(mf "$b" '.bundle_excluded | join(",")')"
    assert_eq "bundle dir is owner-only" "700" "$(stat -c %a "$b" 2>/dev/null || stat -f %Lp "$b")"
    staging="$(mf "$b" .staging)"
    assert_eq "the staging manifest carries the same run_id" "$(mf "$b" .run_id)" "$(jq -r '.run_id // empty' "$staging/run-manifest.json" 2>/dev/null)"
    echo "== removing .build/refresh (the worktree's staging) leaves the bundle intact =="
    rm -rf "$c/repo/.build/refresh"
    [[ ! -e "$staging" ]] && pass "staging is gone" || fail "staging is gone" "absent" "present"
    assert_eq "the bundle manifest still reads" "ERROR" "$(mf "$b" .verdict)"
    [[ -s "$b/daemon.log" ]] && pass "the bundle daemon.log still reads" || fail "the bundle daemon.log still reads" "non-empty" "missing"
  fi
  assert_eq "the user's agent config was handed back" "baseline" "$(cat "$c/home/.claude/settings.json")"
  show_log_on_fail "$before" "$c"
fi

# --- clean: the STAGED path ----------------------------------------------------
if want clean; then
  before=$fails
  echo "== a clean run: STAGED, stamped, bundled =="
  c="$TMP/clean"; mkdir -p "$c"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_REPLAY_MODE=ok
  assert_eq "run-cell.sh exits 0" "0" "$RIG_RC"
  b="$(the_bundle "$c")"
  [[ -n "$b" ]] && pass "a bundle exists" || fail "a bundle exists" "a dir" "none"
  if [[ -n "$b" ]]; then
    assert_eq "verdict is STAGED" "STAGED" "$(mf "$b" .verdict)"
    assert_eq "no failed_at on a run that wrote its verdict" "null" "$(mf "$b" .failed_at)"
    assert_eq "exit_code is 0" "0" "$(mf "$b" .exit_code)"
    common_fields "clean" "$b"
    assert_eq "agent_cli_version_end is RE-READ at exit" "9.9.10" "$(mf "$b" .agent_cli_version_end)"
    [[ -s "$b/reports/staged.json" ]] && pass "bundle holds reports/staged.json" || fail "bundle holds reports/staged.json" "file" "missing"
  fi
  show_log_on_fail "$before" "$c"
fi

# --- timeout: a driver that calls timeout(1) -----------------------------------
if want timeout; then
  before=$fails
  echo "== a driver that calls timeout finds one, whether or not the host ships it =="
  c="$TMP/timeout"; mkdir -p "$c"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_REPLAY_MODE=ok STUB_DRIVER_MODE=timeout
  b="$(the_bundle "$c")"
  assert_eq "the driver's timeout ran its command" "0" "$(cat "$b/timeout.rc" 2>/dev/null)"
  show_log_on_fail "$before" "$c"
fi

# --- armed: the daemon's teardown is still armed when the run dies ------------
if want armed; then
  before=$fails
  echo "== the socket never appears: the handler drains the daemon BEFORE copying =="
  c="$TMP/armed"; mkdir -p "$c"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_DAEMON_MODE=nosock RECORD_DAEMON_SOCK_TICKS=4 RECORD_DAEMON_INT_TICKS=2 RECORD_DAEMON_TERM_TICKS=20
  assert_eq "run-cell.sh exits 1" "1" "$RIG_RC"
  b="$(the_bundle "$c")"
  [[ -n "$b" ]] && pass "a bundle exists" || fail "a bundle exists" "a dir" "none"
  if [[ -n "$b" ]]; then
    assert_eq "error names the missing verdict" "exited_without_verdict" "$(mf "$b" .error)"
    assert_match "failed_at names the spawn line" 'spawn_record_daemon .*\|\| exit 1' "$(mf "$b" '.failed_at.text // empty')"
    # The stub `sleep` ignores SIGINT (an async child of a non-interactive
    # shell), so the ladder reaches TERM. Either way the file exists only if
    # the daemon teardown ran before the copy.
    assert_match "daemon.shutdown was written before the copy" '^sig(int|term)$' "$(cat "$b/daemon.shutdown" 2>/dev/null)"
    common_fields "armed" "$b"
  fi
  assert_eq "the user's agent config was handed back" "baseline" "$(cat "$c/home/.claude/settings.json")"
  show_log_on_fail "$before" "$c"
fi

# --- prespawn: staging exists, the daemon was never armed ---------------------
if want prespawn; then
  before=$fails
  echo "== spawn refuses before arming its teardown: still a bundle, no daemon stop =="
  c="$TMP/prespawn"; mkdir -p "$c"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_DAEMON_MODE=snapfail
  assert_eq "run-cell.sh exits 1" "1" "$RIG_RC"
  b="$(the_bundle "$c")"
  [[ -n "$b" ]] && pass "a bundle exists" || fail "a bundle exists" "a dir" "none"
  if [[ -n "$b" ]]; then
    assert_eq "error names the missing verdict" "exited_without_verdict" "$(mf "$b" .error)"
    assert_eq "no daemon was stopped (none was armed)" "absent" "$([[ -e "$b/daemon.shutdown" ]] && echo present || echo absent)"
    assert_match "failed_at names the spawn line" 'spawn_record_daemon .*\|\| exit 1' "$(mf "$b" '.failed_at.text // empty')"
    common_fields "prespawn" "$b"
  fi
  show_log_on_fail "$before" "$c"
fi

# --- multi: the cross-adapter rig, through its own write_error_manifest -------
if want multi; then
  before=$fails
  echo "== run-cell-multi.sh: its own ERROR verdict is kept, stamped and bundled =="
  c="$TMP/multi"; mkdir -p "$c"
  RIG_ARGS=(pair-turn claudecode)
  run_rig "$c" run-cell-multi.sh STUB_DAEMON_MODE=snapfail
  assert_eq "run-cell-multi.sh exits 1" "1" "$RIG_RC"
  b="$(the_bundle "$c")"
  assert_match "a bundle exists at <root>/_multi/<scenario>-<ts>-<pid>" "/runs/_multi/pair-turn-[0-9]{8}T[0-9]{6}-[0-9]+$" "$b"
  if [[ -n "$b" ]]; then
    assert_eq "the rig's own error code is kept" "daemon_socket_missing" "$(mf "$b" .error)"
    common_fields "multi" "$b"
    assert_eq "start versions are keyed by adapter" '{"claudecode":"9.9.9","codex":"1.2.3"}' "$(mf "$b" '.agent_cli_versions_start | tojson')"
    assert_eq "end versions are re-read per adapter" '{"claudecode":"9.9.10","codex":"1.2.4"}' "$(mf "$b" '.agent_cli_versions_end | tojson')"
  fi
  show_log_on_fail "$before" "$c"
fi

# --- mock: start_recipe_mock's composition, through a signal ---------------------
if want mock; then
  before=$fails
  echo "== a mock-backed cell TERMed mid-drive: the handler stops the mock, then the daemon =="
  c="$TMP/mock"; mkdir -p "$c"
  MOCK_PORT="$(free_port)"
  RIG_ARGS=(claudecode basic-turn)
  run_rig "$c" run-cell.sh STUB_DRIVER_MODE=term
  echo "  (run-cell.sh exited $RIG_RC)"
  MOCK_PORT=""
  mock_pid="$(sed -n 's/^mock: pid \([0-9][0-9]*\) on .*/\1/p' "$c/out.log" | head -1)"
  [[ -n "$mock_pid" ]] && pass "the mock was started (pid $mock_pid)" || fail "the mock was started" "a 'mock: pid N' line" "none"
  assert_eq "no runtime_gap from the trap composition" "" "$(grep -o 'unexpected EXIT trap.*' "$c/out.log")"
  assert_eq "the runner does not exit 0 (or 5, the composition's refusal)" "nonzero-not-5" \
    "$( (( RIG_RC != 0 && RIG_RC != 5 )) && echo nonzero-not-5 || echo "rc=$RIG_RC")"
  # bash re-raises TERM after the EXIT handler, so the process exits 128+15
  # whatever the handler returns (review of PR #2242, finding 3).
  assert_eq "the TERMed runner really exits 143" "143" "$RIG_RC"
  if [[ -n "$mock_pid" ]]; then
    if kill -0 "$mock_pid" 2>/dev/null; then
      fail "the handler stopped the mock" "pid $mock_pid gone" "still running"; kill "$mock_pid" 2>/dev/null
    else
      pass "the handler stopped the mock"
    fi
  fi
  b="$(the_bundle "$c")"
  [[ -n "$b" ]] && pass "a bundle exists" || fail "a bundle exists" "a dir" "none"
  if [[ -n "$b" ]]; then
    assert_eq "error names the missing verdict" "exited_without_verdict" "$(mf "$b" .error)"
    assert_eq "exit_code is the handler's status for a verdict-less run (1), not the 143 bash re-raises" "1" "$(mf "$b" .exit_code)"
    assert_match "error_detail names a signal as a cause" 'fatal signal' "$(mf "$b" '.error_detail // empty')"
    assert_match "the daemon was stopped too, after the mock" '^sig(int|term)$' "$(cat "$b/daemon.shutdown" 2>/dev/null)"
    [[ -s "$b/mock.log" ]] && pass "bundle holds mock.log" || fail "bundle holds mock.log" "non-empty" "missing"
    assert_eq "bundle leaves out the mock binary" "absent" "$([[ -e "$b/mock-server" ]] && echo present || echo absent)"
    capture_stopped_first "mock" "$b"
    common_fields "mock" "$b"
  fi
  show_log_on_fail "$before" "$c"
fi

# --- deadpipe: the stdout reader goes away while the daemon is armed ------------
if want deadpipe; then
  before=$fails
  echo "== run-cell.sh … | a reader that leaves: daemon stopped, config handed back, bundle written =="
  c="$TMP/deadpipe"; mkdir -p "$c"
  RIG_ARGS=(claudecode script-turn)
  run_rig_dead_stdout "$c" run-cell.sh STUB_DRIVER_MODE=deadpipe
  echo "  (run-cell.sh exited $RIG_RC)"
  # Preconditions: without them a green below would prove nothing.
  assert_eq "the driver saw the daemon up and the config modified, before the reader left" \
    "daemon=alive config=modified-by-stub-daemon" "$(cat "$c/driver.saw" 2>/dev/null)"
  assert_eq "the reader left while the driver ran" "gone" "$([[ -e "$c/reader.gone" ]] && echo gone || echo never)"
  assert_eq "the runner ended at a write into the dead pipe (141)" "141" "$RIG_RC"
  dpid="$(cat "$c/h/stub-daemon.pid" 2>/dev/null)"
  state=unknown
  if [[ -n "$dpid" ]]; then
    for _ in $(seq 1 100); do kill -0 "$dpid" 2>/dev/null || { state=dead; break; }; sleep 0.05; done
    [[ "$state" == dead ]] || { state=ALIVE; kill "$dpid" 2>/dev/null; }   # never leave the stub behind
  fi
  assert_eq "the daemon was stopped (polled 5 s)" "dead" "$state"
  assert_eq "the user's agent config was handed back" "baseline" "$(cat "$c/home/.claude/settings.json")"
  b="$(the_bundle "$c")"
  [[ -n "$b" ]] && pass "a bundle exists" || fail "a bundle exists" "a dir" "none"
  if [[ -n "$b" ]]; then
    assert_eq "it carries the fallback verdict" "ERROR exited_without_verdict" "$(mf "$b" '"\(.verdict) \(.error)"')"
    assert_eq "exit_code is the 141 the runner exited with" "141" "$(mf "$b" .exit_code)"
    assert_eq "daemon.shutdown was written before the copy" "sigint" "$(cat "$b/daemon.shutdown" 2>/dev/null)"
    capture_stopped_first "deadpipe" "$b"
    common_fields "deadpipe" "$b"
  fi
  show_log_on_fail "$before" "$c"
fi

# --- multiterm: run-cell-multi.sh TERMed with its capture attached -------------
if want multiterm; then
  before=$fails
  echo "== run-cell-multi.sh TERMed while its drivers run: the capture is stopped before the daemon =="
  c="$TMP/multiterm"; mkdir -p "$c"
  RIG_ARGS=(pair-turn claudecode)
  run_rig "$c" run-cell-multi.sh STUB_DRIVER_MODE=term
  # bash re-raises TERM after the EXIT handler: 128+15.
  assert_eq "the TERMed runner exits 143" "143" "$RIG_RC"
  b="$(the_bundle "$c")"
  assert_match "a bundle exists at <root>/_multi/<scenario>-<ts>-<pid>" "/runs/_multi/pair-turn-[0-9]{8}T[0-9]{6}-[0-9]+$" "$b"
  if [[ -n "$b" ]]; then
    assert_eq "error names the missing verdict" "exited_without_verdict" "$(mf "$b" .error)"
    assert_match "the daemon was stopped, after the capture" '^sig(int|term)$' "$(cat "$b/daemon.shutdown" 2>/dev/null)"
    # The capture was running: the handler's log holds its grade.
    assert_match "the handler graded the capture it stopped" '^ui capture: [0-9]+ frame' \
      "$(grep -h '^ui capture: [0-9]' "$b/exit-handler.log" 2>/dev/null | head -1)"
    capture_stopped_first "multiterm" "$b"
    common_fields "multiterm" "$b"
  fi
  show_log_on_fail "$before" "$c"
fi

# Every case's record daemon is gone by now: the runner stopped it, or its EXIT
# handler did. One still running was left behind by the run; each one found
# here is reported and then stopped, so no run of this test, mutated or not,
# leaves one behind. As run under 3.2.57 and 5.3.20 with run-bundle-mutations'
# row 1 applied (the EXIT handler never armed), the replay and multiterm cases
# each left one while the runners registered their observers' teardown after
# spawn_record_daemon (28168b518): the refusal exited 5 with the daemon up.
# drive-daemon-mutations' rows 40 and 41 hold that.
for pidf in "$TMP"/*/h/stub-daemon.pid; do
  [[ -f "$pidf" ]] || continue
  case_name="${pidf#"$TMP/"}"
  case_name="${case_name%%/*}"
  dpid="$(cat "$pidf" 2>/dev/null)"
  if [[ -n "$dpid" ]] && kill -0 "$dpid" 2>/dev/null; then
    fail "$case_name: the run left no record daemon running" "pid $dpid gone" "still running"
    kill "$dpid" 2>/dev/null
  fi
done

echo ""
if [[ "$ran" -eq 0 ]]; then
  echo "run-cell-bundle_test: RUN_BUNDLE_E2E_ONLY='$ONLY' matched no case — refusing to report a pass" >&2
  exit 1
fi
if [[ "$fails" -eq 0 ]]; then
  echo "run-cell-bundle_test: ALL PASS ($ran case(s))"
else
  echo "run-cell-bundle_test: $fails FAILED" >&2
  exit 1
fi
