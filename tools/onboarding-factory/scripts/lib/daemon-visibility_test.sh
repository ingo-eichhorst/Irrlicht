#!/usr/bin/env bash
# daemon-visibility_test.sh — unit tests for daemon-visibility.sh (#2225): the
# every-run websocket capture, the slow-discovery watch, and the promote
# allow-list the capture must stay off. Plain bash; run directly or via
# scripts/smoke-test.sh.
#
# The capture runs the REAL replaydata/_lib/drive/capture-session-updates.mjs
# against a stub websocket server (node, written below), so what is checked is
# the bytes the script writes, not a stand-in for them. The discovery watch
# runs against a stub curl that answers from a numbered sequence of snapshots.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$DIR/../../../.." && pwd)"
# shellcheck source=daemon-visibility.sh
source "$DIR/daemon-visibility.sh"

fails=0
passes=0
pass() { echo "  PASS: $1"; passes=$((passes + 1)); return 0; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }

# DAEMON_VISIBILITY_ONLY=<section> runs the shared setup and one section, so
# tools/lib/drive-daemon-mutations_test.sh can run the section a mutation
# targets instead of the whole file (replaydata/agents/mistral-vibe-v3/
# driver-stub_test.sh's DRIVER_STUB_ONLY is the precedent). Unset runs them
# all. An unknown name is refused, and a section that ran no assertion fails:
# a selection that ran nothing must not read as a pass.
DV_SECTIONS="capture refusal hang preflight scan discovery headless note unpolled poll watch-orphan exit-stop order compose promote"
ONLY="${DAEMON_VISIBILITY_ONLY:-}"
if [[ -n "$ONLY" && " $DV_SECTIONS " != *" $ONLY "* ]]; then
  echo "daemon-visibility_test: unknown DAEMON_VISIBILITY_ONLY='$ONLY' (one of: $DV_SECTIONS)" >&2
  exit 2
fi
want_section() { [[ -z "$ONLY" || "$ONLY" == "$1" ]]; }

for tool in jq node; do
  command -v "$tool" >/dev/null 2>&1 || { echo "daemon-visibility_test: $tool is required and not on PATH — this test cannot run" >&2; exit 1; }
done
# A node that cannot run the capture is a broken rig, not a skip.
ui_capture_preflight || { echo "daemon-visibility_test: the capture cannot run on this host" >&2; exit 1; }

TMP="$(mktemp -d)"
SERVER_PID=""
HANG_PID=""
cleanup() {
  # Reaped, so a section run alone (DAEMON_VISIBILITY_ONLY) does not print the
  # shell's "Terminated" notice for a server no section stopped.
  [[ -z "$SERVER_PID" ]] || { kill "$SERVER_PID"; wait "$SERVER_PID"; } 2>/dev/null || true
  [[ -z "$HANG_PID" ]] || { kill "$HANG_PID"; wait "$HANG_PID"; } 2>/dev/null || true
  rm -rf "$TMP"
}
trap cleanup EXIT

# poll_until <seconds> <description> <command...> — poll a condition to a
# deadline; on timeout say how long it waited.
poll_until() {
  local secs="$1" what="$2" t0
  shift 2
  t0=$(date +%s)
  while ! "$@" 2>/dev/null; do
    if (( $(date +%s) - t0 >= secs )); then
      echo "    (gave up waiting for $what after ${secs}s)"
      return 1
    fi
    sleep 0.1
  done
  return 0
}
lines_at_least() { [[ -f "$1" && "$(wc -l < "$1" | tr -d ' ')" -ge "$2" ]]; }
pid_gone() { ! kill -0 "$1"; }

# ─── a stub irrlichd websocket endpoint ────────────────────────────────────
# Answers any upgrade, records the path it was asked for, sends every line of
# <frames-file> as one text frame ("<LF>" in a line becomes a raw newline), and
# closes when the client does. Prints its port to <port-file> once it listens.
cat > "$TMP/ws-stub.mjs" <<'MJS'
import { createServer } from "node:http";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
const [portFile, framesFile, pathFile] = process.argv.slice(2);
const frames = readFileSync(framesFile, "utf8").split("\n").filter(Boolean).map((l) => l.replaceAll("<LF>", "\n"));
const frame = (text) => {
  const p = Buffer.from(text, "utf8");
  const head = p.length < 126 ? Buffer.from([0x81, p.length]) : Buffer.from([0x81, 126, p.length >> 8, p.length & 255]);
  return Buffer.concat([head, p]);
};
const server = createServer((req, res) => { res.writeHead(404); res.end(); });
server.on("upgrade", (req, socket) => {
  writeFileSync(pathFile, req.url);
  const accept = createHash("sha1").update(req.headers["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest("base64");
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  for (const f of frames) socket.write(frame(f));
  socket.on("data", (b) => { if ((b[0] & 0x0f) === 8) { socket.end(Buffer.from([0x88, 0])); } });
  socket.on("error", () => {});
});
server.listen(0, "127.0.0.1", () => writeFileSync(portFile, String(server.address().port)));
MJS

SID='session-2225-bbbb'
printf '%s\n' \
  "{\"type\":\"session_updated\",\"session\":{\"session_id\":\"$SID\",\"state\":\"working\",\"cost\":12345678901234567890}}" \
  'not a json frame' \
  "{\"type\":\"session_updated\",\"session\":{\"session_id\":\"$SID\",\"state\":\"ready\"}}" \
  '{"type":"session_updated",<LF>"cost":12345678901234567890}' > "$TMP/frames"
node "$TMP/ws-stub.mjs" "$TMP/port" "$TMP/frames" "$TMP/path" &
SERVER_PID=$!
poll_until 10 "the stub websocket server to listen" test -s "$TMP/port" || { echo "daemon-visibility_test: the stub server never listened" >&2; exit 1; }
BIND="127.0.0.1:$(cat "$TMP/port")"

# A node with no global WebSocket, running the REAL capture script: a wrapper
# that execs this host's node with --no-experimental-websocket, a flag the
# Node 24 CLI docs list (test.yml pins 24). The script's own guard must exit 3,
# and the start is a refusal that names the node, not a timeout. Checked here,
# for every section: a node that still has a WebSocket under the flag, or
# rejects the flag, would make the old-node checks pass or fail for a reason
# that is not the guard.
REAL_NODE="$(command -v node)"
mkdir -p "$TMP/nows"
printf '#!/usr/bin/env bash\nexec "%s" --no-experimental-websocket "$@"\n' "$REAL_NODE" > "$TMP/nows/node"
chmod +x "$TMP/nows/node"
NOWS_VERSION="$("$TMP/nows/node" --version 2>/dev/null)"
if [[ -n "$NOWS_VERSION" ]] && "$TMP/nows/node" -e 'process.exit(typeof WebSocket === "undefined" ? 0 : 1)' 2>/dev/null; then
  echo "  setup: $REAL_NODE --no-experimental-websocket ($NOWS_VERSION) has no global WebSocket, so the old-node checks run the real guard"
else
  fail "no-WebSocket node" "$REAL_NODE --no-experimental-websocket (${NOWS_VERSION:-no version}) still has a WebSocket or rejects the flag — the old-node checks cannot run"
fi

if want_section capture; then
  echo "== every frame lands in ui-updates.jsonl with a receive time =="
  ST="$TMP/staging-capture"
  mkdir -p "$ST"
  before_ms="$(visibility_now_ms)"
  if start_ui_capture "$BIND" "$ST" >/dev/null; then pass "start_ui_capture opened the stream"; else fail "start" "rc=$? log=$(cat "$ST/ui-capture.log" 2>/dev/null)"; fi
  poll_until 10 "four captured frames" lines_at_least "$ST/ui-updates.jsonl" 4 || true
  stop_ui_capture >/dev/null 2>&1
  after_ms="$(visibility_now_ms)"
  OUT="$ST/ui-updates.jsonl"
  if [[ "$(cat "$TMP/path" 2>/dev/null)" == "/api/v1/sessions/stream" ]]; then pass "it asked for /api/v1/sessions/stream"; else fail "path" "asked for [$(cat "$TMP/path" 2>/dev/null)]"; fi
  if [[ "$(wc -l < "$OUT" | tr -d ' ')" == "4" ]]; then pass "one line per frame (4)"; else fail "line count" "$(wc -l < "$OUT" 2>/dev/null) lines"; fi
  if jq -e --argjson lo "$before_ms" --argjson hi "$after_ms" -n '[inputs] | length == 4 and all(.[]; (.recv_ms | type) == "number" and .recv_ms >= $lo and .recv_ms <= $hi)' "$OUT" >/dev/null 2>&1; then
    pass "every line carries a recv_ms inside the run's own wall-clock window"
  else
    fail "recv_ms" "$(head -c 400 "$OUT")"
  fi
  if [[ "$(sed -n 1p "$OUT")" == *"\"frame\":{\"type\":\"session_updated\",\"session\":{\"session_id\":\"$SID\",\"state\":\"working\",\"cost\":12345678901234567890}}}" ]]; then
    pass "a JSON frame is kept byte for byte (a 20-digit number is not rounded)"
  else
    fail "frame bytes" "$(sed -n 1p "$OUT")"
  fi
  if jq -e -s '.[1].frame_text == "not a json frame" and (.[1] | has("frame") | not)' "$OUT" >/dev/null 2>&1; then
    pass "a non-JSON frame is kept as frame_text, so the line still parses"
  else
    fail "non-JSON frame" "$(sed -n 2p "$OUT")"
  fi
  if [[ "$(sed -n 4p "$OUT")" == *'"frame":{"type":"session_updated", "cost":12345678901234567890}}' ]]; then
    pass "a frame with a raw newline stays on one line, its 20-digit number not rounded"
  else
    fail "multi-line frame" "$(sed -n 4p "$OUT")"
  fi
  if jq -e '.status == "stopped" and .frames == 4 and .stamped == 4 and .file == "ui-updates.jsonl"' <<<"$UI_CAPTURE_JSON" >/dev/null; then
    pass "UI_CAPTURE_JSON reports stopped, 4 frames, 4 stamped"
  else
    fail "UI_CAPTURE_JSON" "$UI_CAPTURE_JSON"
  fi
  if jq -e '.ui_capture.status == "stopped" and (has("discovery") | not)' <<<"$(visibility_manifest_json)" >/dev/null; then
    pass "the manifest fragment carries ui_capture and leaves out the discovery that never ran"
  else
    fail "manifest fragment" "$(visibility_manifest_json)"
  fi

  echo "== the capture stops itself when the shell that started it is gone =="
  ST="$TMP/staging-orphan"
  mkdir -p "$ST"
  bash -c 'source "$1"; daemon_capture_start "$2" "$3/out.jsonl" "$3/ready" 10 || exit 1; echo "$DAEMON_CAPTURE_PID" > "$3/pid"' \
    bash "$ROOT/replaydata/_lib/drive/daemon.sh" "$BIND" "$ST"
  orphan="$(cat "$ST/pid" 2>/dev/null)"
  if [[ -n "$orphan" ]] && poll_until 5 "the orphaned capture to exit" pid_gone "$orphan"; then
    pass "an orphaned capture exits on its own (the --attach path, where the daemon stays up)"
  else
    fail "orphan" "pid ${orphan:-<none>} still running"
    [[ -z "$orphan" ]] || kill "$orphan" 2>/dev/null
  fi
fi

if want_section refusal; then
  echo "== a capture that cannot open is refused before the driver =="
  ST="$TMP/staging-refused"
  mkdir -p "$ST"
  if UI_CAPTURE_READY_TIMEOUT_S=2 start_ui_capture "127.0.0.1:1" "$ST" >/dev/null 2>&1; then
    fail "refused port" "a privileged port was accepted"
  else
    pass "a refused address returns non-zero"
  fi
  kill "$SERVER_PID" 2>/dev/null; wait "$SERVER_PID" 2>/dev/null; SERVER_PID=""
  if UI_CAPTURE_READY_TIMEOUT_S=2 start_ui_capture "$BIND" "$ST" >/dev/null 2>"$TMP/dead.err"; then
    fail "no daemon" "the capture claimed to open with nothing listening"
    stop_ui_capture >/dev/null 2>&1
  else
    pass "nothing listening returns non-zero"
  fi
  if jq -e '.status == "unready"' <<<"$UI_CAPTURE_JSON" >/dev/null; then pass "UI_CAPTURE_JSON says unready"; else fail "unready json" "$UI_CAPTURE_JSON"; fi
  # Nothing listening refuses the connection at once: the capture exits 1 well
  # inside its timeout, so the refusal says it exited rather than that it timed
  # out, and the log the runner points at holds the capture's own line.
  if grep -q "the websocket capture exited (rc=1) before it opened" "$TMP/dead.err" &&
     ! grep -q "did not open within" "$TMP/dead.err"; then
    pass "a capture that dies at once is reported as an exit, not a timeout"
  else
    fail "dead capture message" "$(cat "$TMP/dead.err")"
  fi
  if grep -qF "websocket error before the stream opened on ws://$BIND/api/v1/sessions/stream" "$ST/ui-capture.log" 2>/dev/null; then
    pass "the capture's error listener writes what it saw to ui-capture.log"
  else
    fail "dead capture log" "ui-capture.log holds [$(cat "$ST/ui-capture.log" 2>/dev/null)]"
  fi

  # $TMP/nows/node (setup, above) runs the real script without a WebSocket.
  out="$(PATH="$TMP/nows:$PATH" daemon_capture_start 127.0.0.1:9999 "$ST/o.jsonl" "$ST/o.ready" 5 2>&1)"; rc=$?
  if [[ -n "$NOWS_VERSION" && $rc -eq 1 && "$out" == *"$NOWS_VERSION has no global WebSocket"* ]]; then
    pass "a node without WebSocket is refused at capture start (rc 1), by version"
  else
    fail "capture start on an old node" "rc=$rc out=$out"
  fi
fi

if want_section hang; then
  echo "== a capture that never opens is stopped, not left attached =="
  # A listener that accepts the TCP connection and never answers the upgrade: the
  # capture is alive at the timeout, so daemon_capture_start must stop it. A node
  # wrapper records the capture's pid (exec keeps it), so the check observes the
  # capture process itself.
  ST="$TMP/staging-hang"
  mkdir -p "$ST"
  cat > "$TMP/hang-server.mjs" <<'MJS'
import { createServer } from "node:net";
import { writeFileSync } from "node:fs";
const s = createServer((sock) => { sock.on("error", () => {}); });
s.listen(0, "127.0.0.1", () => writeFileSync(process.argv[2], String(s.address().port)));
MJS
  node "$TMP/hang-server.mjs" "$TMP/hang.port" &
  HANG_PID=$!
  mkdir -p "$TMP/pidnode"
  printf '#!/usr/bin/env bash\necho "$$" >> "%s"\nexec "%s" "$@"\n' "$TMP/pidnode.pids" "$REAL_NODE" > "$TMP/pidnode/node"
  chmod +x "$TMP/pidnode/node"
  # Start the wrapper once before the timed part, and forget the pid it wrote.
  # macOS holds up the first start of a new program: 0.3 s here on a calm host,
  # over 5 s with 24 started at once, 0.04 s the second time (2026-12-25). The
  # capture below has 2 s, so without this the wrapper had often not run when
  # they were over: 13 of 32 runs, 16 at a time.
  "$TMP/pidnode/node" -e 0 || fail "pid-recording node" "the wrapper does not run"
  : > "$TMP/pidnode.pids"
  if poll_until 10 "the hanging listener to listen" test -s "$TMP/hang.port"; then
    rc=0
    (PATH="$TMP/pidnode:$PATH"; hash -r
     daemon_capture_start "127.0.0.1:$(cat "$TMP/hang.port")" "$ST/h.jsonl" "$ST/h.ready" 2 "$ST/h.log") 2>"$TMP/hang.err" || rc=$?
    hang_capture="$(head -n1 "$TMP/pidnode.pids" 2>/dev/null)"
    if [[ $rc -eq 2 ]] && grep -q "did not open within 2s" "$TMP/hang.err"; then
      pass "a capture still waiting at the timeout returns 2 and says it did not open in time"
    else
      fail "hang rc" "rc=$rc err=$(cat "$TMP/hang.err")"
    fi
    if [[ -z "$hang_capture" ]]; then
      fail "alive-timeout stop" "the pid-recording node wrapper never ran — nothing was observed"
    elif poll_until 3 "the timed-out capture to be gone" pid_gone "$hang_capture"; then
      pass "the timed-out capture was stopped before daemon_capture_start returned"
    else
      fail "alive-timeout stop" "capture pid $hang_capture is still attached after daemon_capture_start returned 2"
      kill "$hang_capture" 2>/dev/null
    fi
    # The stop closes a socket that is still connecting, which fires node's
    # `error` event. That error is our own doing, not the daemon's, so the log
    # the runner points at must not report a websocket error.
    if [[ -f "$ST/h.log" ]] && ! grep -q "websocket error" "$ST/h.log"; then
      pass "a capture stopped at the timeout logs no websocket error of its own making"
    else
      fail "hang log" "h.log holds [$(cat "$ST/h.log" 2>/dev/null || echo '<no log file>')]"
    fi
  else
    fail "hang listener" "the hanging listener never wrote its port — the alive-timeout check did not run"
  fi
  kill "$HANG_PID" 2>/dev/null; wait "$HANG_PID" 2>/dev/null; HANG_PID=""
fi

# ─── discovery ──────────────────────────────────────────────────────────────
STUBS="$TMP/stubs"
mkdir -p "$STUBS"
# A response of "!fail" is a daemon that did not answer (curl exits 7). Each
# call also appends its wall-clock millisecond to "times", so the interval the
# watch polls at is observable.
cat > "$STUBS/curl" <<'STUB'
#!/usr/bin/env bash
n=$(( $(cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE_CURL_DIR/calls"
perl -MTime::HiRes=time -e 'printf("%d\n", time() * 1000)' >> "$FAKE_CURL_DIR/times"
f="$FAKE_CURL_DIR/$n.json"
[[ -f "$f" ]] || f="$FAKE_CURL_DIR/last.json"
[[ "$(cat "$f")" != '!fail' ]] || exit 7
cat "$f"
STUB
chmod +x "$STUBS/curl"
# Every watch below and in the composition polls every 50 ms, not 0.5 s.
export IRRLICHT_ONBOARD_DISCOVERY_POLL_S=0.05
# fake_daemon <name> <response>... — call N answers response N; the last repeats
fake_daemon() {
  local name="$1" i=0 r
  shift
  FAKE_CURL_DIR="$TMP/$name"
  rm -rf "$FAKE_CURL_DIR"   # a reused name must not inherit a call count
  mkdir -p "$FAKE_CURL_DIR"
  for r in "$@"; do
    i=$((i + 1))
    printf '%s' "$r" > "$FAKE_CURL_DIR/$i.json"
    printf '%s' "$r" > "$FAKE_CURL_DIR/last.json"
  done
  export FAKE_CURL_DIR
}
row() { # <session_id> <cwd> — one listed agent row
  printf '{"session_id":"%s","state":"working","adapter":"claude-code","cwd":"%s"}' "$1" "$2"
}
snapshot() { local IFS=,; printf '{"groups":[{"agents":[%s]}]}' "$*"; }

# discover <name> <warn-s> <polls|found> [headless <preferred-id> <actual-id> [<transcript>]]
# — run a watch for a staging dir whose cwd is $ST/cwd, then stop it. With a
# number, stop once the stub has answered that many polls; with "found", once
# the watch has exited on its own, which it does after writing the session it
# found. Either wait giving up is a FAIL. With headless, the watch also gets
# <preferred-id> and the stop <actual-id> and <transcript>: run-cell.sh's
# arguments for a driver.sh cell, whose agent runs outside $ST/cwd.
discover() {
  local name="$1" warn="$2" until="$3" mode="${4:-}" pref="${5:-}" actual="${6:-}" transcript="${7:-}"
  ST="$TMP/staging-$name"
  mkdir -p "$ST"
  ERR="$TMP/$name.err"
  [[ "$mode" == headless ]] || { pref=""; actual=""; transcript=""; }
  PATH="$STUBS:$PATH" IRRLICHT_ONBOARD_DISCOVERY_WARN_S="$warn" start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" "$pref" 2>"$ERR"
  if [[ "$until" == found ]]; then
    poll_until 10 "the watch to exit after finding the session" pid_gone "$DISCOVERY_WATCH_PID" ||
      fail "$name: wait" "the watch never found the session and exited (polls=$(calls))"
  else
    poll_until 10 "$until stub polls" calls_at_least "$until" ||
      fail "$name: wait" "the stub answered $(calls) poll(s), wanted $until"
  fi
  stop_discovery_watch "$actual" "$transcript" >"$TMP/$name.out" 2>>"$ERR"
}
calls() { cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0; }
calls_at_least() { [[ "$(calls)" -ge "$1" ]]; }
# The staging dirs' parent as the kernel reports a cwd (symlinks resolved).
CANON="$(cd "$TMP" && pwd -P)"

if want_section scan; then
  echo "== discovery scan: what counts as the run's session =="
  # scan <name> <cwd> <id> <rows-json> — one discovery_scan against a
  # one-snapshot stub; sets OUT (the printed lines) and RC.
  scan() {
    fake_daemon "$1" "{\"groups\":[{\"agents\":[$4]}]}"
    OUT="$(PATH="$STUBS:$PATH" discovery_scan http://127.0.0.1:9999 "$2" "$3" 2>&1)"
    RC=$?
  }
  r() { printf '{"session_id":"%s","adapter":"a","cwd":"%s"}' "$1" "$2"; }
  # has_line <kind> <session-id> — a scan line with those first two fields and
  # adapter "a" (the fourth field, the transcript path or "-", is not compared).
  has_line() { awk -F'\t' -v k="$1" -v s="$2" '$1 == k && $2 == s && $3 == "a" { f = 1 } END { exit !f }' <<<"$OUT"; }
  P=/runs/x/cwd
  scan cwdmatch "$P" "" "$(r other-1 /else/where),$(r proc-11 "$P"),$(r "${P##*/}x-1" "${P}x"),$(r real-sub "$P/sub")"
  if [[ $RC -eq 0 ]] && has_line session real-sub a && has_line presession proc-11 a &&
     [[ "$(grep -c '^session' <<<"$OUT")" == "1" ]]; then
    pass "a directory under the cwd is the session, a proc- row the presession, a lookalike prefix is neither"
  else
    fail "cwd match" "rc=$RC out=[$OUT]"
  fi
  scan slot "$P" "" "$(r slot-2 "$P-2")"
  if has_line session slot-2 a; then pass "a <cwd>-2 slot matches"; else fail "slot" "out=[$OUT]"; fi
  scan emptycwd "" "" "$(r other-1 /else/where),$(r other-2 "$P")"
  if ! grep -q '^session\|^presession' <<<"$OUT"; then pass "an empty cwd matches nothing"; else fail "empty cwd" "out=[$OUT]"; fi
  scan byid "" "pref-uuid-1" "$(r other-1 /repo/root),$(r pref-uuid-1 /repo/root)"
  if has_line session pref-uuid-1 a && [[ "$(grep -c '^session' <<<"$OUT")" == "1" ]]; then
    pass "the preferred id alone finds the session, wherever it runs (a headless cell)"
  else
    fail "id match" "out=[$OUT]"
  fi
  scan idnocwd "$P" "pref-uuid-2" '{"session_id":"pref-uuid-2","adapter":"a"}'
  if has_line session pref-uuid-2 a; then pass "an id match needs no cwd on the row"; else fail "id without cwd" "out=[$OUT]"; fi
  scan aider-scan "$P" "" "{\"session_id\":\"proc-77\",\"adapter\":\"a\",\"cwd\":\"$P\",\"transcript_path\":\"$P/.aider.chat.history.md\"}"
  if has_line session proc-77 a && ! has_line presession proc-77 a && has_line listed proc-77 a; then
    pass "a proc- row with a transcript_path is a real session (aider keeps its proc- id)"
  else
    fail "aider proc- session" "out=[$OUT]"
  fi
  scan listed "$P" "" "$(r other-1 /else/where),$(r proc-11 "$P"),$(r real-sub "$P/sub")"
  if has_line listed other-1 a && has_line listed real-sub a && ! has_line listed proc-11 a; then
    pass "each real session is printed as listed, matched or not; placeholders are not"
  else
    fail "listed" "out=[$OUT]"
  fi
fi

if want_section discovery; then
  echo "== discovery finds the run's own session, not its neighbours =="
  fake_daemon found \
    "$(snapshot "$(row other-1 /somewhere/else)")" \
    "$(snapshot "$(row other-1 /somewhere/else)" "$(row proc-4242 "$CANON/staging-found/cwd")")" \
    "$(snapshot "$(row proc-4242 "$CANON/staging-found/cwd")" "$(row "$SID" "$CANON/staging-found/cwd-2")")"
  discover found 10 found
  if jq -e --arg sid "$SID" '.status == "seen" and .session_id == $sid and (.discovery_ms | type) == "number" and .discovery_ms >= 0' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "the real session under the run's cwd (a -2 slot) is the discovery"
  else
    fail "found" "$DISCOVERY_JSON"
  fi
  if jq -e '(.presession_ms | type) == "number" and .presession_ms <= .discovery_ms' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "the proc- placeholder is recorded as presession_ms and does not count as discovery"
  else
    fail "presession" "$DISCOVERY_JSON"
  fi
  if ! grep -q 'discovery took' "$ERR"; then pass "no warning under the threshold"; else fail "quiet" "$(cat "$ERR")"; fi
  if jq -e '(.discovery_ms | type) == "number" and .discovery.status == "seen"' <<<"$(visibility_manifest_json)" >/dev/null; then
    pass "the manifest fragment carries discovery_ms"
  else
    fail "manifest discovery_ms" "$(visibility_manifest_json)"
  fi

  echo "== a slow discovery warns live =="
  fake_daemon slow '{"groups":[]}' "$(snapshot "$(row "$SID" "$CANON/staging-slow/cwd")")"
  discover slow 0 found
  if grep -qE "WARNING: discovery took [0-9]+\.[0-9]s, expected <0s — session $SID" "$ERR"; then
    pass "past the threshold it prints 'discovery took Ns, expected <Xs'"
  else
    fail "warning" "$(cat "$ERR")"
  fi

  echo "== a session that never appears is null, never 0 =="
  fake_daemon never "$(snapshot "$(row other-1 /somewhere/else)")"
  discover never 10 3
  if jq -e '.status == "not_seen" and .discovery_ms == null and .presession_ms == null' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "not_seen with discovery_ms null"
  else
    fail "never" "$DISCOVERY_JSON"
  fi
  if jq -e '(.polls | type) == "number" and .polls >= 1' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "not_seen carries the number of snapshots the watch read (at least one)"
  else
    fail "never: polls" "$DISCOVERY_JSON"
  fi
  if jq -e 'has("discovery_ms") and .discovery_ms == null' <<<"$(visibility_manifest_json)" >/dev/null; then
    pass "the manifest says discovery_ms null rather than leaving it out"
  else
    fail "manifest null" "$(visibility_manifest_json)"
  fi

  echo "== aider: its proc- row becomes the session once it has a transcript =="
  aider_row() { # <transcript-path-or-empty>
    printf '{"session_id":"proc-7777","state":"working","adapter":"aider","cwd":"%s"%s}' \
      "$CANON/staging-aider/cwd" "${1:+,\"transcript_path\":\"$1\"}"
  }
  fake_daemon aider "$(snapshot "$(aider_row "")")" "$(snapshot "$(aider_row "$CANON/staging-aider/cwd/.aider.chat.history.md")")"
  discover aider 10 found
  if jq -e '.status == "seen" and .session_id == "proc-7777" and .matched_by == "live"
            and (.presession_ms | type) == "number" and .presession_ms <= .discovery_ms' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "the placeholder is the presession, the same id with a transcript_path the discovery"
  else
    fail "aider" "$DISCOVERY_JSON"
  fi

  echo "== a poll the daemon does not answer is counted, not fatal =="
  fake_daemon unread '!fail' "$(snapshot "$(row "$SID" "$CANON/staging-unread/cwd")")"
  discover unread 10 found
  if jq -e --arg sid "$SID" '.status == "seen" and .session_id == $sid and .unreadable_polls == 1' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "one unanswered poll is unreadable_polls 1, and the watch carried on"
  else
    fail "unreadable" "$DISCOVERY_JSON"
  fi

  echo "== a row with no cwd never matches =="
  fake_daemon nocwd "{\"groups\":[{\"agents\":[{\"session_id\":\"$SID\",\"state\":\"working\"}]}]}"
  discover nocwd 10 3
  if jq -e '.status == "not_seen"' <<<"$DISCOVERY_JSON" >/dev/null; then pass "a cwd-less row is not_seen"; else fail "nocwd" "$DISCOVERY_JSON"; fi
fi

if want_section headless; then
  echo "== a headless cell: the preferred id finds it live =="
  fake_daemon headless-pref "$(snapshot "$(row other-1 /repo/root)" "$(row pref-2225 /repo/root)")"
  discover headless-pref 10 found headless pref-2225 pref-2225
  if jq -e '.status == "seen" and .session_id == "pref-2225" and .matched_by == "live"
            and .preferred_id == "pref-2225"' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "an agent outside the run's cwd is found live by the preferred id (claudecode's driver.sh honours it)"
  else
    fail "headless preferred id" "$DISCOVERY_JSON"
  fi

  echo "== a headless cell whose agent picks its own id: found after the run =="
  fake_daemon after-run "$(snapshot "$(row other-1 /repo/root)")" \
    "$(snapshot "$(row other-1 /repo/root)" "$(row codex-own-id /repo/root)")"
  discover after-run 0 4 headless pref-ignored codex-own-id
  if jq -e '.status == "seen" and .session_id == "codex-own-id" and .matched_by == "actual_id"
            and (.discovery_ms | type) == "number" and .actual_id == "codex-own-id"' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "after-run: the id the driver reported is looked up among the sessions the watch saw listed"
  else
    fail "after-run" "$DISCOVERY_JSON"
  fi
  if grep -q 'found after the run by the id its driver reported' "$ERR"; then
    pass "past the threshold, the warning fires at the stop"
  else
    fail "after-run warning" "$(cat "$ERR")"
  fi
  fake_daemon after-run-none "$(snapshot "$(row other-1 /repo/root)")"
  discover after-run-none 10 3 headless pref-ignored never-listed
  if jq -e '.status == "not_seen" and .discovery_ms == null' <<<"$DISCOVERY_JSON" >/dev/null &&
     grep -q "never listed this run's session" "$ERR"; then
    pass "a reported id the daemon never listed is not_seen, and says what it looked for"
  else
    fail "after-run never" "$DISCOVERY_JSON $(cat "$ERR")"
  fi

  echo "== a headless pi cell: the daemon's id is not the driver's, so the transcript path finds it =="
  # pi's driver.sh reports the transcript header's bare uuid; the daemon names the
  # session after the transcript file, <ts>_<uuid> (the committed pi recording
  # 2026-08-22-14-14-18: header id 01a02964-…, transcript_new session_id
  # 2026-08-22T12-14-17-692Z_01a02964-…). The id never matches; the path does.
  PI_UUID=01a02964-a85c-723a-86dd-e21128028d99
  PI_SID="2026-08-22T12-14-17-692Z_$PI_UUID"
  PI_TRANSCRIPT="/h/.pi/agent/sessions/--repo-root--/$PI_SID.jsonl"
  pi_row() { # [<transcript-path>]
    printf '{"session_id":"%s","state":"working","adapter":"pi","cwd":"/repo/root"%s}' "$PI_SID" "${1:+,\"transcript_path\":\"$1\"}"
  }
  fake_daemon pi-after "$(snapshot "$(row other-1 /repo/root)")" \
    "$(snapshot "$(row other-1 /repo/root)" "$(pi_row "$PI_TRANSCRIPT")")"
  discover pi-after 10 4 headless pref-ignored "$PI_UUID" "$PI_TRANSCRIPT"
  if jq -e --arg sid "$PI_SID" --arg id "$PI_UUID" '.status == "seen" and .session_id == $sid and .matched_by == "transcript_path"
            and (.discovery_ms | type) == "number" and .actual_id == $id' <<<"$DISCOVERY_JSON" >/dev/null &&
     ! grep -q "never listed" "$ERR"; then
    pass "pi: the session listed as <ts>_<uuid> is found by the transcript path its driver reported"
  else
    fail "pi after-run" "$DISCOVERY_JSON $(cat "$ERR")"
  fi
  # The path can arrive after the id: transcript_path is omitempty in the
  # snapshot. The discovery time is still the first time the session was listed.
  fake_daemon pi-late-path "$(snapshot "$(pi_row "")")" "$(snapshot "$(pi_row "$PI_TRANSCRIPT")")"
  discover pi-late-path 10 4 headless pref-ignored "$PI_UUID" "$PI_TRANSCRIPT"
  first_listed="$(awk -F'\t' -v sid="$PI_SID" '$1 == "listed" && $2 == sid { print $4; exit }' "$ST/discovery.tsv")"
  if [[ -n "$first_listed" ]] &&
     jq -e --arg sid "$PI_SID" --argjson first "$first_listed" '.status == "seen" and .session_id == $sid
            and .matched_by == "transcript_path" and .discovery_ms == $first' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "pi: a path that appears after the id still times discovery from the first listing ($first_listed ms)"
  else
    fail "pi late path" "first listed=[${first_listed}] $DISCOVERY_JSON"
  fi
  # A session listed with no adapter (adapter is omitempty in the snapshot, and
  # the daemon backfills sessions it found before their adapter was known): the
  # scan writes "-" in that column, because a tab-split read merges an empty
  # field into the next and would read the path as the adapter.
  # printf, not a literal: as a command argument, "$(snapshot "{…,…}")" is
  # brace-expanded by bash 3.2.57 into one snapshot call per comma-separated
  # member, braces gone, so the stub served JSON jq could not read (as run in
  # a probe; 5.3.20 keeps one word, and an assignment expands under neither).
  noadapter_row() { printf '{"session_id":"%s","state":"working","cwd":"/repo/root","transcript_path":"%s"}' "$PI_SID" "$PI_TRANSCRIPT"; }
  fake_daemon no-adapter "$(snapshot "$(noadapter_row)")"
  discover no-adapter 10 3 headless pref-ignored "$PI_UUID" "$PI_TRANSCRIPT"
  if jq -e --arg sid "$PI_SID" '.status == "seen" and .session_id == $sid and .matched_by == "transcript_path"
            and .adapter == null' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "a session with no adapter is still found by its transcript path, adapter null"
  else
    fail "no-adapter after-run" "$DISCOVERY_JSON"
  fi
fi

if want_section note; then
  echo "== a headless cell past WARN_S: the live note and the after-run result agree =="
  # The driver's own id is known only once it returns, so live the watch can only
  # say what it looked for; after the run the same session is found as listed from
  # the first poll. Neither line may contradict the other.
  fake_daemon note "$(snapshot "$(row codex-own-note /repo/root)")"
  ST="$TMP/staging-note"
  mkdir -p "$ST"
  ERR="$TMP/note.err"
  PATH="$STUBS:$PATH" IRRLICHT_ONBOARD_DISCOVERY_WARN_S=1 start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" pref-note 2>"$ERR"
  poll_until 10 "the live note" grep -q "still polling" "$ERR" || fail "note: wait" "no live note within 10s: [$(cat "$ERR")]"
  stop_discovery_watch codex-own-note "" >"$TMP/note.out" 2>>"$ERR"
  if grep -q "no listed session is under .* or has id pref-note — still polling" "$ERR" &&
     ! grep -q "this run's session is not recognised" "$ERR"; then
    pass "the live note names what it matched against, not that the session is absent"
  else
    fail "live note" "$(cat "$ERR")"
  fi
  if jq -e '.status == "seen" and .matched_by == "actual_id"' <<<"$DISCOVERY_JSON" >/dev/null &&
     grep -q "session codex-own-note, listed then and matched after the run by the id its driver reported" "$TMP/note.out"; then
    pass "the after-run line says the session was listed then and matched only after the run"
  else
    fail "after-run line" "$DISCOVERY_JSON out=[$(cat "$TMP/note.out")]"
  fi
fi

if want_section unpolled; then
  echo "== a watch that never read a snapshot is unpolled, not not_seen =="
  # A curl that never answers before the watch is stopped: no poll completed, so
  # whether the session was listed is unknown. The stub marks that it started and
  # then waits for its release, to a 2 s bound (the real request's --max-time),
  # and fails. bash 3.2 holds the watch's SIGTERM until that request returns
  # (measured: the stop took the stub's whole bound under 3.2.57, not under
  # 5.3.20), so one unanswered poll may be counted; none can be answered.
  BLOCK="$TMP/block"
  mkdir -p "$BLOCK/stubs"
  cat > "$BLOCK/stubs/curl" <<STUB
#!/usr/bin/env bash
touch "$BLOCK/started"
for i in \$(seq 20); do [[ -e "$BLOCK/release" ]] && break; sleep 0.1; done
exit 7
STUB
  chmod +x "$BLOCK/stubs/curl"
  ST="$TMP/staging-unpolled"
  mkdir -p "$ST"
  ERR="$TMP/unpolled.err"
  PATH="$BLOCK/stubs:$PATH" start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" "" 2>"$ERR"
  poll_until 10 "the watch's first request" test -e "$BLOCK/started" || fail "unpolled: wait" "the watch never asked the daemon"
  stop_discovery_watch some-id "" >/dev/null 2>>"$ERR"
  touch "$BLOCK/release"
  if jq -e '.status == "unpolled" and .polls == 0 and .discovery_ms == null' <<<"$DISCOVERY_JSON" >/dev/null &&
     grep -q "never read a session snapshot" "$ERR" && ! grep -q "never listed this run's session" "$ERR"; then
    pass "no completed poll reads unpolled, and says it could not look"
  else
    fail "unpolled" "$DISCOVERY_JSON $(cat "$ERR")"
  fi
  fake_daemon unread-only '!fail'
  discover unread-only 10 3
  if jq -e '.status == "unpolled" and .polls == 0 and .unreadable_polls >= 2' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "a daemon that never answered is unpolled too, with its unanswered polls counted"
  else
    fail "unread only" "$DISCOVERY_JSON"
  fi
fi

if want_section poll; then
  echo "== a bad poll interval is refused, not busy-looped =="
  # poll_gap <name> — the milliseconds between the stub's first two calls.
  poll_gap() {
    local t
    t="$(head -n2 "$TMP/$1/times" 2>/dev/null)"
    [[ "$(grep -c . <<<"$t")" == "2" ]] || { echo ""; return 0; }
    echo $(( $(sed -n 2p <<<"$t") - $(sed -n 1p <<<"$t") ))
  }
  for bad in abc 0 -1; do
    fake_daemon "poll$bad" "$(snapshot "$(row other-1 /somewhere/else)")"
    ST="$TMP/staging-poll$bad"
    mkdir -p "$ST"
    PATH="$STUBS:$PATH" IRRLICHT_ONBOARD_DISCOVERY_POLL_S="$bad" start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" "" 2>"$TMP/poll$bad.err"
    poll_until 10 "two polls" calls_at_least 2 || true
    stop_discovery_watch >/dev/null 2>&1
    gap="$(poll_gap "poll$bad")"
    if grep -q "IRRLICHT_ONBOARD_DISCOVERY_POLL_S must be a positive number of seconds, got '$bad' — using 0.5" "$TMP/poll$bad.err" &&
       [[ -n "$gap" ]] && (( gap >= 400 )); then
      pass "POLL_S=$bad is refused and the watch polls every 0.5 s (${gap} ms between polls)"
    else
      fail "poll interval $bad" "gap=[${gap}] ms err=[$(sort -u "$TMP/poll$bad.err" | head -3)]"
    fi
  done
fi

if want_section watch-orphan; then
  echo "== the watch stops itself when the shell that started it is gone =="
  # The owner shell waits for the watch's first poll, so the watch is known to be
  # running, then exits without stopping it (an abort, or --attach).
  fake_daemon orphan-watch "$(snapshot "$(row other-1 /somewhere/else)")"
  ST="$TMP/staging-orphan-watch"
  mkdir -p "$ST"
  PATH="$STUBS:$PATH" bash -c '
    source "$1"
    start_discovery_watch 127.0.0.1:9999 "$2" "$2/cwd" "" 2>/dev/null
    for i in $(seq 100); do [[ -s "$FAKE_CURL_DIR/calls" ]] && break; sleep 0.1; done
    echo "$DISCOVERY_WATCH_PID" > "$2/watch.pid"' bash "$DIR/daemon-visibility.sh" "$ST"
  wpid="$(cat "$ST/watch.pid" 2>/dev/null)"
  if [[ -z "$wpid" || "$(calls)" -lt 1 ]]; then
    fail "watch orphan" "the watch never polled (pid ${wpid:-<none>}, polls $(calls)) — nothing was observed"
    [[ -z "$wpid" ]] || kill "$wpid" 2>/dev/null
  elif poll_until 5 "the orphaned watch to exit" pid_gone "$wpid"; then
    pass "an orphaned watch exits on its own once its owner shell is gone"
  else
    fail "watch orphan" "watch pid $wpid still running 5s after its owner exited"
    kill "$wpid" 2>/dev/null
  fi
fi

if want_section exit-stop; then
  echo "== an exit that skipped the runner's stops: the handler's teardown stops both =="
  # stop_visibility_on_exit is what both runners register with
  # run_bundle_add_teardown, so lib/run-bundle.sh's EXIT handler calls it
  # before it drains the daemon. Both observers are running when it is called:
  # the watch against the stub curl, the capture against a websocket endpoint
  # of this section's own (an earlier section stops the shared one).
  fake_daemon exit-stop "$(snapshot "$(row other-1 /somewhere/else)")"
  ST="$TMP/staging-exit-stop"
  mkdir -p "$ST"
  : > "$ST/frames"
  node "$TMP/ws-stub.mjs" "$ST/port" "$ST/frames" "$ST/path" &
  es_server=$!
  poll_until 10 "this section's websocket endpoint to listen" test -s "$ST/port" || true
  PATH="$STUBS:$PATH" start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" "" 2>/dev/null
  [[ ! -s "$ST/port" ]] || start_ui_capture "127.0.0.1:$(cat "$ST/port")" "$ST" >/dev/null 2>&1
  wpid="$DISCOVERY_WATCH_PID" cpid="$UI_CAPTURE_PID"
  # The watch's own record, not the stub's call count: the watch writes its
  # poll row only once the answer is read, and a stop in between reads
  # "unpolled" (as run under bash 3.2.57).
  if [[ -z "$wpid" || -z "$cpid" ]] ||
     ! poll_until 10 "the watch's first recorded poll" grep -q $'^poll\t' "$ST/discovery.tsv"; then
    fail "exit-stop" "nothing to stop (watch ${wpid:-<none>}, capture ${cpid:-<none>}, polls $(calls)) — nothing was observed"
  else
    rc=0
    stop_visibility_on_exit >"$TMP/exit-stop.out" 2>"$TMP/exit-stop.err" || rc=$?
    if [[ $rc -eq 0 ]] && pid_gone "$wpid" 2>/dev/null && pid_gone "$cpid" 2>/dev/null &&
       jq -e '.status == "stopped"' <<<"$UI_CAPTURE_JSON" >/dev/null 2>&1 &&
       jq -e '.status == "not_seen" and .polls >= 1' <<<"$DISCOVERY_JSON" >/dev/null 2>&1; then
      pass "the teardown stops a running watch and capture and grades both (rc 0)"
    else
      fail "exit-stop running" "rc=$rc ui=[$UI_CAPTURE_JSON] discovery=[$DISCOVERY_JSON] err=[$(head -c 300 "$TMP/exit-stop.err")]"
    fi
    # In the handler stdout is exit-handler.log and stderr is still the
    # caller's: a dead pipe under `run-cell.sh … 2>&1 | head`. Under bash 3.2 a
    # stderr write that fails stays buffered and reaches the handler's next
    # file write, daemon.shutdown (review of 08f01378d, run). So the teardown
    # writes its grades, warnings included, to stdout alone. Here the watch
    # read no session and the capture no frame, so both stops also warn, and
    # those warnings are stderr writes inside the stops.
    if [[ ! -s "$TMP/exit-stop.err" ]] && grep -q '^ui capture: ' "$TMP/exit-stop.out" &&
       grep -q '^discovery: the daemon never listed' "$TMP/exit-stop.out" &&
       grep -q '^WARNING: the websocket capture received no frame' "$TMP/exit-stop.out"; then
      pass "the teardown writes both grades to stdout (the handler's log) and nothing to stderr"
    else
      fail "exit-stop stderr" "stdout=[$(head -c 300 "$TMP/exit-stop.out")] stderr=[$(head -c 300 "$TMP/exit-stop.err")]"
    fi
    # After the runner's own stops (here, the call above) it does nothing. A
    # lock: both stops were already no-ops once run. Not in $(…), so a changed
    # DISCOVERY_JSON or UI_CAPTURE_JSON would be seen here.
    before="$DISCOVERY_JSON|$UI_CAPTURE_JSON"
    rc=0
    stop_visibility_on_exit >"$TMP/exit-stop-again.out" 2>&1 || rc=$?
    out="$(cat "$TMP/exit-stop-again.out")"
    if [[ $rc -eq 0 && -z "$out" && "$DISCOVERY_JSON|$UI_CAPTURE_JSON" == "$before" ]]; then
      pass "after the runner's own stops the teardown does nothing, and says nothing"
    else
      fail "exit-stop again" "rc=$rc out=[$out]"
    fi
  fi
  # Leave nothing running and no state behind for the sections that follow.
  { stop_discovery_watch; stop_ui_capture; } >/dev/null 2>&1
  { kill "$es_server"; wait "$es_server"; } 2>/dev/null
fi

if want_section headless; then
  echo "== a second stop changes nothing =="
  before="$DISCOVERY_JSON"
  stop_discovery_watch never-listed >/dev/null 2>&1
  if [[ "$DISCOVERY_JSON" == "$before" ]]; then pass "stop_discovery_watch is a no-op once stopped"; else fail "watch idempotent" "$DISCOVERY_JSON"; fi
  UI_CAPTURE_JSON='{"status":"unready","start_rc":2}'
  stop_ui_capture >/dev/null 2>&1
  if [[ "$UI_CAPTURE_JSON" == '{"status":"unready","start_rc":2}' ]]; then
    pass "stop_ui_capture leaves a capture that never ran as it was"
  else
    fail "capture idempotent" "$UI_CAPTURE_JSON"
  fi
fi

if want_section preflight; then
  echo "== the node preflight =="
  if ui_capture_preflight 2>/dev/null; then pass "this node has a global WebSocket"; else fail "preflight" "refused the node this suite runs on"; fi
  # $TMP/nows/node (setup, above) runs the real script without a WebSocket:
  # its guard exits 3 for the --preflight ask.
  if out="$(PATH="$TMP/nows:$PATH" ui_capture_preflight 2>&1)"; then
    fail "old node" "a node without WebSocket was accepted"
  elif [[ -n "$NOWS_VERSION" && "$out" == *"$NOWS_VERSION has no global WebSocket"* ]]; then
    pass "a node without WebSocket is refused, by version"
  else
    fail "old node message" "$out"
  fi
  # Any other failure of the preflight (here a capture script that is not there)
  # is said as what it is: only exit 3 means "no WebSocket".
  # shellcheck disable=SC2034 # read by daemon_capture_preflight, from the sourced daemon.sh
  if out="$(DAEMON_CAPTURE_MJS="$TMP/no-such-capture.mjs"; ui_capture_preflight 2>&1)"; then
    fail "preflight other failure" "a missing capture script was accepted"
  elif [[ "$out" != *"has no global WebSocket"* && "$out" == *"could not run $TMP/no-such-capture.mjs"* ]]; then
    pass "a preflight that fails for another reason names the script, not a missing WebSocket"
  else
    fail "preflight other failure" "$out"
  fi
  # hash -r: bash would otherwise still find the node it looked up earlier.
  # shellcheck disable=SC2123 # emptying PATH is the point: a host with no node.
  if out="$(PATH=/nonexistent; hash -r; ui_capture_preflight 2>&1)"; then
    fail "no node" "a host without node was accepted"
  elif [[ "$out" == *"node is not on PATH"* ]]; then
    pass "no node at all is refused"
  else
    fail "no node message" "$out"
  fi
fi

if want_section discovery; then
  echo "== no address: no watch, and said so =="
  ST="$TMP/staging-noaddr"
  mkdir -p "$ST"
  start_discovery_watch "" "$ST" "$ST/cwd" 2>/dev/null
  if [[ -z "$DISCOVERY_WATCH_PID" ]] && jq -e '.status == "no_address" and .discovery_ms == null' <<<"$DISCOVERY_JSON" >/dev/null; then
    pass "an empty address starts nothing and reports no_address"
  else
    fail "no address" "pid=$DISCOVERY_WATCH_PID $DISCOVERY_JSON"
  fi
fi

# ─── the rig's own composition, under the rig's own shell options ──────────
# run-cell.sh runs `set -euo pipefail`; everything above runs without -e. This
# replays run-cell.sh's call sequence in a child under -euo pipefail, against a
# real capture and a stub daemon, for each way a run can end: a background job
# reaped by `wait`, an empty `grep`/`jq` under pipefail or a false `(( ))` would
# abort the rig here, after the driver and before the manifest. The order of
# those calls in the shipped run-cell.sh is checked first, so this composition
# cannot drift from the one that runs.
# assert_order <label> <file> <line>... — each <line> occurs exactly once in
# <file>, as a whole line once a trailing "  # comment" is dropped, in the order
# given. The comment is dropped so that rewording one (#2242 rewords the one on
# run-cell-multi.sh's stop_record_daemon line) does not read as a moved call.
assert_order() {
  local label="$1" file="$2" needle n order="" code
  shift 2
  code="$(sed -E 's/[[:space:]]+# .*$//' "$file")"
  for needle in "$@"; do
    n="$(grep -n -x -F -- "$needle" <<<"$code" | cut -d: -f1)"
    [[ "$(grep -c -x -F -- "$needle" <<<"$code")" == "1" ]] || n="missing-or-repeated"
    order="$order $n"
  done
  if [[ "$order" != *missing* ]] && [[ "$(tr ' ' '\n' <<<"$order" | sed '/^$/d')" == "$(tr ' ' '\n' <<<"$order" | sed '/^$/d' | sort -n)" ]]; then
    pass "$label: each call appears once, in order (lines$order)"
  else
    fail "rig order ($label)" "line numbers:$order"
  fi
}
if want_section order; then
  echo "== the runners call the lib in the order this composition replays =="
  # The observers' teardown joins the bundle's EXIT handler before the daemon
  # is spawned: a refused registration then exits with nothing left running.
  assert_order run-cell.sh "$ROOT/tools/onboarding-factory/scripts/run-cell.sh" \
    'run_bundle_add_teardown stop_visibility_on_exit || {' \
    'ui_capture_preflight || exit 1' \
    '  spawn_record_daemon "$DAEMON" "$STAGING" "$ONBOARD_BIND" "$ONBOARD_HOME" "$ADAPTER" || exit 1' \
    'start_ui_capture "$ONBOARD_BIND" "$STAGING" || exit 1' \
    'start_discovery_watch "$ONBOARD_BIND" "$STAGING" "${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}" "$UUID"' \
    '# BEGIN driver_pid_capture' \
    'ACTUAL_UUID="$(cat "$STAGING/session.uuid" 2>/dev/null || true)"' \
    '# END driver_teardown_gate' \
    'stop_discovery_watch "$ACTUAL_UUID" "$TRANSCRIPT"' \
    'stop_ui_capture' \
    "# Flush the daemon's recorder before we curate."
  assert_order run-cell-multi.sh "$ROOT/tools/onboarding-factory/scripts/run-cell-multi.sh" \
    'run_bundle_add_teardown stop_visibility_on_exit || {' \
    '  stop_ui_capture' \
    'ui_capture_preflight || { write_error_manifest "ui_capture_unready"; exit 1; }' \
    'spawn_record_daemon "$DAEMON" "$STAGING" "$ONBOARD_BIND" "$ONBOARD_HOME" "$ADAPTERS_CSV" \' \
    'start_ui_capture "$ONBOARD_BIND" "$STAGING" || { write_error_manifest "ui_capture_unready"; exit 1; }' \
    'stop_ui_capture' \
    'stop_record_daemon || TEARDOWN_RC=$?'
  # Each runner's write_error_manifest stops its observers BEFORE it grades them
  # into the manifest: visibility_manifest_json leaves out a part that is still
  # "running", so a stop placed after the jq write would drop ui_capture and
  # discovery from every ERROR manifest. assert_order over the function body
  # alone, so the order is checked inside the function, not against the file.
  # wem_order <runner-label> <runner> <line>...
  wem_order() {
    local label="$1" file="$2" body="$TMP/wem-$1"
    shift 2
    sed -n '/^write_error_manifest() {/,/^}/p' "$file" > "$body"
    if [[ ! -s "$body" ]]; then
      fail "write_error_manifest ($label)" "could not extract it from $file — the order check did not run"
      return 0
    fi
    assert_order "$label write_error_manifest" "$body" "$@"
  }
  wem_order run-cell.sh "$ROOT/tools/onboarding-factory/scripts/run-cell.sh" \
    '  stop_discovery_watch "${ACTUAL_UUID:-}" "${TRANSCRIPT:-}"' \
    '  stop_ui_capture' \
    '    --argjson visibility "$(visibility_manifest_json)" \' \
    '    > "$MANIFEST"'
  wem_order run-cell-multi.sh "$ROOT/tools/onboarding-factory/scripts/run-cell-multi.sh" \
    '  stop_ui_capture' \
    '    --argjson visibility "$(visibility_manifest_json)" \' \
    '    > "$MANIFEST"'
fi

if want_section compose; then
  cat > "$TMP/rig-compose.sh" <<'RIG'
#!/usr/bin/env bash
set -euo pipefail
# <lib> <bind> <staging> <cwd> <expect-frames> [<server-pid-to-kill-before-the-stops>]
source "$1"
BIND="$2" STAGING="$3" CWD="$4" EXPECT_FRAMES="$5" KILL_SERVER="${6:-}" UUID=pref-compose ACTUAL_UUID=pref-compose TRANSCRIPT=""
# wait_for <what> <command...> — the driver's stand-in: poll to a 10 s deadline.
wait_for() {
  local what="$1" i
  shift
  for (( i = 0; i < 100; i++ )); do
    if "$@"; then return 0; fi
    sleep 0.1
  done
  echo "rig-compose: gave up waiting for $what after 10s" >&2
  return 1
}
# Three polls, or a watch that already found its session and exited.
polled() { [[ "$(cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0)" -ge 3 ]] || ! kill -0 "$DISCOVERY_WATCH_PID" 2>/dev/null; }
framed() { [[ "$(wc -l < "$STAGING/ui-updates.jsonl" | tr -d ' ')" -ge "$EXPECT_FRAMES" ]]; }
capture_gone() { ! kill -0 "$UI_CAPTURE_PID" 2>/dev/null; }
start_ui_capture "$BIND" "$STAGING" || {
  # run-cell-multi.sh's refusal: an ERROR manifest carrying the fragment.
  jq -n --argjson visibility "$(visibility_manifest_json)" \
    '{verdict: "ERROR", error: "ui_capture_unready"} + $visibility' > "$STAGING/run-manifest.json"
  echo REFUSED
  exit 7
}
start_discovery_watch "$BIND" "$STAGING" "$CWD" "$UUID"
wait_for "three discovery polls (or the watch's own exit)" polled
wait_for "$EXPECT_FRAMES captured frame(s)" framed
if [[ -n "$KILL_SERVER" ]]; then
  kill "$KILL_SERVER"
  wait_for "the capture to see the stream close" capture_gone
fi
stop_discovery_watch "$ACTUAL_UUID" "$TRANSCRIPT"
stop_ui_capture
jq -n --argjson visibility "$(visibility_manifest_json)" '{verdict: "STAGED"} + $visibility' > "$STAGING/run-manifest.json"
echo COMPOSED
RIG

  # start_stub <name> <frames-file> — a fresh stub websocket endpoint; sets
  # STUB_PID and STUB_BIND.
  start_stub() {
    rm -f "$TMP/$1.port"
    node "$TMP/ws-stub.mjs" "$TMP/$1.port" "$2" "$TMP/$1.path" &
    STUB_PID=$!
    poll_until 10 "stub $1 to listen" test -s "$TMP/$1.port" || return 1
    STUB_BIND="127.0.0.1:$(cat "$TMP/$1.port")"
  }
  # compose <name> <bind> <expect-frames> [kill-pid] — run the composition; sets
  # COMPOSE_RC, COMPOSE_OUT, COMPOSE_ERR and COMPOSE_MANIFEST.
  compose() {
    local name="$1" bind="$2" frames="$3" kill_pid="${4:-}"
    ST="$TMP/compose-$name"
    mkdir -p "$ST"
    COMPOSE_RC=0
    COMPOSE_OUT="$(PATH="$STUBS:$PATH" UI_CAPTURE_READY_TIMEOUT_S=3 IRRLICHT_ONBOARD_DISCOVERY_WARN_S=10 \
      bash "$TMP/rig-compose.sh" "$DIR/daemon-visibility.sh" "$bind" "$ST" "$ST/cwd" "$frames" "$kill_pid" 2>"$ST/err")" || COMPOSE_RC=$?
    COMPOSE_ERR="$(cat "$ST/err")"
    COMPOSE_MANIFEST="$(cat "$ST/run-manifest.json" 2>/dev/null || echo '{}')"
  }

  echo "== composition: session seen, capture stopped =="
  printf '%s\n' '{"type":"session_updated","n":1}' '{"type":"session_updated","n":2}' > "$TMP/frames-two"
  start_stub seen "$TMP/frames-two"
  fake_daemon compose-seen "$(snapshot "$(row "$SID" "$CANON/compose-seen/cwd")")"
  compose seen "$STUB_BIND" 2
  kill "$STUB_PID" 2>/dev/null; wait "$STUB_PID" 2>/dev/null
  if [[ "$COMPOSE_RC" == "0" && "$COMPOSE_OUT" == *COMPOSED* ]] &&
     jq -e '.ui_capture.status == "stopped" and .ui_capture.frames == 2 and .ui_capture.stamped == 2
            and .discovery.status == "seen" and (.discovery_ms | type) == "number"' <<<"$COMPOSE_MANIFEST" >/dev/null; then
    pass "the rig reaches its manifest with ui_capture stopped and discovery seen"
  else
    fail "compose seen" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
  fi

  echo "== composition: session never listed, daemon gone before the stops =="
  start_stub early "$TMP/frames-two"
  fake_daemon compose-early "$(snapshot "$(row other-1 /somewhere/else)")"
  compose early "$STUB_BIND" 2 "$STUB_PID"
  wait "$STUB_PID" 2>/dev/null
  if [[ "$COMPOSE_RC" == "0" && "$COMPOSE_OUT" == *COMPOSED* ]] &&
     jq -e '.ui_capture.status == "ended_early" and .discovery.status == "not_seen" and .discovery_ms == null' <<<"$COMPOSE_MANIFEST" >/dev/null &&
     [[ "$COMPOSE_ERR" == *"had already ended before teardown"* ]]; then
    pass "an early-ended capture and an unseen session still reach the manifest, and say so"
  else
    fail "compose early" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
  fi

  echo "== composition: no frame at all =="
  : > "$TMP/frames-none"
  start_stub none "$TMP/frames-none"
  fake_daemon compose-none "$(snapshot "$(row "$SID" "$CANON/compose-none/cwd")")"
  compose none "$STUB_BIND" 0
  kill "$STUB_PID" 2>/dev/null; wait "$STUB_PID" 2>/dev/null
  if [[ "$COMPOSE_RC" == "0" && "$COMPOSE_OUT" == *COMPOSED* ]] &&
     jq -e '.ui_capture.status == "stopped" and .ui_capture.frames == 0 and .ui_capture.stamped == 0' <<<"$COMPOSE_MANIFEST" >/dev/null &&
     [[ "$COMPOSE_ERR" == *"received no frame at all"* ]]; then
    pass "an empty capture reaches the manifest as frames 0, with a warning"
  else
    fail "compose none" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
  fi

  echo "== composition: no daemon address =="
  compose noaddr "" 0
  if [[ "$COMPOSE_RC" == "7" && "$COMPOSE_OUT" == REFUSED ]] &&
     jq -e '.error == "ui_capture_unready" and .ui_capture.status == "unready" and .ui_capture.start_rc == 1' <<<"$COMPOSE_MANIFEST" >/dev/null; then
    pass "the rig refuses through its own branch, and the fragment says unready"
  else
    fail "compose noaddr" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
  fi
fi

# ─── the capture stays off the promote allow-list ──────────────────────────
if want_section promote; then
  echo "== ui-updates.jsonl is not promoted =="
  PROMOTE="$ROOT/tools/promote-recording.sh"
  allow="$(sed -n '/^populate_recording() {/,/^}/p' "$PROMOTE" | sed -n '/for f in /,/; do/p')"
  if [[ "$allow" == *"session_updates.jsonl"* && "$allow" == *"events.jsonl"* ]]; then
    pass "found populate_recording's allow-list (it names events.jsonl and session_updates.jsonl)"
    if [[ "$allow" != *"ui-updates"* ]]; then
      pass "ui-updates.jsonl is absent from it"
    else
      fail "allow-list" "ui-updates.jsonl is on the promote allow-list: $allow"
    fi
  else
    fail "allow-list" "could not find populate_recording's allow-list in $PROMOTE — the check did not run"
  fi
fi

echo
# A selected section that ran no assertion checked nothing (see the top).
if [[ -n "$ONLY" && $passes -eq 0 && $fails -eq 0 ]]; then
  fail "section $ONLY" "ran no assertion — nothing was checked"
fi
if [[ $fails -eq 0 ]]; then
  echo "daemon-visibility_test: ALL PASS${ONLY:+ (section $ONLY only)}"
else
  echo "daemon-visibility_test: $fails FAILED" >&2
  exit 1
fi
