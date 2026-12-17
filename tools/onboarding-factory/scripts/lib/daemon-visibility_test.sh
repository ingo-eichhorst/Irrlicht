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
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }

for tool in jq node; do
  command -v "$tool" >/dev/null 2>&1 || { echo "daemon-visibility_test: $tool is required and not on PATH — this test cannot run" >&2; exit 1; }
done
# The capture script uses node's global WebSocket client. A node without it
# cannot run the capture at all, which is a broken rig, not a skip.
if ! node -e 'process.exit(typeof WebSocket === "function" ? 0 : 1)'; then
  echo "daemon-visibility_test: $(node --version) has no global WebSocket — the capture cannot run on this node" >&2
  exit 1
fi

TMP="$(mktemp -d)"
SERVER_PID=""
cleanup() {
  [[ -z "$SERVER_PID" ]] || kill "$SERVER_PID" 2>/dev/null || true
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
# <frames-file> as one text frame, and closes when the client does. Prints
# its port to <port-file> once it listens.
cat > "$TMP/ws-stub.mjs" <<'MJS'
import { createServer } from "node:http";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
const [portFile, framesFile, pathFile] = process.argv.slice(2);
const frames = readFileSync(framesFile, "utf8").split("\n").filter(Boolean);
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
  "{\"type\":\"session_updated\",\"session\":{\"session_id\":\"$SID\",\"state\":\"ready\"}}" > "$TMP/frames"
node "$TMP/ws-stub.mjs" "$TMP/port" "$TMP/frames" "$TMP/path" &
SERVER_PID=$!
poll_until 10 "the stub websocket server to listen" test -s "$TMP/port" || { echo "daemon-visibility_test: the stub server never listened" >&2; exit 1; }
BIND="127.0.0.1:$(cat "$TMP/port")"

echo "== every frame lands in ui-updates.jsonl with a receive time =="
ST="$TMP/staging-capture"
mkdir -p "$ST"
before_ms="$(visibility_now_ms)"
if start_ui_capture "$BIND" "$ST" >/dev/null; then pass "start_ui_capture opened the stream"; else fail "start" "rc=$? log=$(cat "$ST/ui-capture.log" 2>/dev/null)"; fi
poll_until 10 "three captured frames" lines_at_least "$ST/ui-updates.jsonl" 3 || true
stop_ui_capture >/dev/null 2>&1
after_ms="$(visibility_now_ms)"
OUT="$ST/ui-updates.jsonl"
if [[ "$(cat "$TMP/path" 2>/dev/null)" == "/api/v1/sessions/stream" ]]; then pass "it asked for /api/v1/sessions/stream"; else fail "path" "asked for [$(cat "$TMP/path" 2>/dev/null)]"; fi
if [[ "$(wc -l < "$OUT" | tr -d ' ')" == "3" ]]; then pass "one line per frame (3)"; else fail "line count" "$(wc -l < "$OUT" 2>/dev/null) lines"; fi
if jq -e --argjson lo "$before_ms" --argjson hi "$after_ms" -n '[inputs] | length == 3 and all(.[]; (.recv_ms | type) == "number" and .recv_ms >= $lo and .recv_ms <= $hi)' "$OUT" >/dev/null 2>&1; then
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
if jq -e '.status == "stopped" and .frames == 3 and .stamped == 3 and .file == "ui-updates.jsonl"' <<<"$UI_CAPTURE_JSON" >/dev/null; then
  pass "UI_CAPTURE_JSON reports stopped, 3 frames, 3 stamped"
else
  fail "UI_CAPTURE_JSON" "$UI_CAPTURE_JSON"
fi
if jq -e '.ui_capture.status == "stopped" and (has("discovery") | not)' <<<"$(visibility_manifest_json)" >/dev/null; then
  pass "the manifest fragment carries ui_capture and leaves out the discovery that never ran"
else
  fail "manifest fragment" "$(visibility_manifest_json)"
fi

echo "== the capture stops itself when its parent shell is gone =="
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

echo "== a capture that cannot open is refused before the driver =="
ST="$TMP/staging-refused"
mkdir -p "$ST"
if UI_CAPTURE_READY_TIMEOUT_S=2 start_ui_capture "127.0.0.1:1" "$ST" >/dev/null 2>&1; then
  fail "refused port" "a privileged port was accepted"
else
  pass "a refused address returns non-zero"
fi
kill "$SERVER_PID" 2>/dev/null; wait "$SERVER_PID" 2>/dev/null; SERVER_PID=""
if UI_CAPTURE_READY_TIMEOUT_S=2 start_ui_capture "$BIND" "$ST" >/dev/null 2>&1; then
  fail "no daemon" "the capture claimed to open with nothing listening"
  stop_ui_capture >/dev/null 2>&1
else
  pass "nothing listening returns non-zero"
fi
if jq -e '.status == "unready"' <<<"$UI_CAPTURE_JSON" >/dev/null; then pass "UI_CAPTURE_JSON says unready"; else fail "unready json" "$UI_CAPTURE_JSON"; fi

# ─── discovery ──────────────────────────────────────────────────────────────
STUBS="$TMP/stubs"
mkdir -p "$STUBS"
cat > "$STUBS/curl" <<'STUB'
#!/usr/bin/env bash
n=$(( $(cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$FAKE_CURL_DIR/calls"
f="$FAKE_CURL_DIR/$n.json"
[[ -f "$f" ]] || f="$FAKE_CURL_DIR/last.json"
cat "$f"
STUB
chmod +x "$STUBS/curl"
# fake_daemon <name> <response>... — call N answers response N; the last repeats
fake_daemon() {
  local name="$1" i=0 r
  shift
  FAKE_CURL_DIR="$TMP/$name"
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

# discover <name> <warn-s> <polls-to-wait-for> [found] — run a watch for a
# staging dir whose cwd is $ST/cwd until the stub has answered <polls> times,
# then stop it. With [found], first wait for the watch to exit on its own,
# which it does once it has written the session it found.
discover() {
  local name="$1" warn="$2" polls="$3" found="${4:-}"
  ST="$TMP/staging-$name"
  mkdir -p "$ST"
  ERR="$TMP/$name.err"
  PATH="$STUBS:$PATH" IRRLICHT_ONBOARD_DISCOVERY_WARN_S="$warn" start_discovery_watch 127.0.0.1:9999 "$ST" "$ST/cwd" 2>"$ERR"
  poll_until 10 "$polls stub polls" calls_at_least "$polls" || true
  [[ -z "$found" ]] || poll_until 5 "the watch to exit after finding the session" pid_gone "$DISCOVERY_WATCH_PID" || true
  stop_discovery_watch >/dev/null 2>>"$ERR"
}
calls_at_least() { [[ "$(cat "$FAKE_CURL_DIR/calls" 2>/dev/null || echo 0)" -ge "$1" ]]; }

echo "== discovery finds the run's own session, not its neighbours =="
CANON="$(cd "$TMP" && pwd -P)"
fake_daemon found \
  "$(snapshot "$(row other-1 /somewhere/else)")" \
  "$(snapshot "$(row other-1 /somewhere/else)" "$(row proc-4242 "$CANON/staging-found/cwd")")" \
  "$(snapshot "$(row proc-4242 "$CANON/staging-found/cwd")" "$(row "$SID" "$CANON/staging-found/cwd-2")")"
discover found 10 3 found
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
discover slow 0 2 found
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
if jq -e 'has("discovery_ms") and .discovery_ms == null' <<<"$(visibility_manifest_json)" >/dev/null; then
  pass "the manifest says discovery_ms null rather than leaving it out"
else
  fail "manifest null" "$(visibility_manifest_json)"
fi

echo "== a row with no cwd never matches =="
fake_daemon nocwd "{\"groups\":[{\"agents\":[{\"session_id\":\"$SID\",\"state\":\"working\"}]}]}"
discover nocwd 10 3
if jq -e '.status == "not_seen"' <<<"$DISCOVERY_JSON" >/dev/null; then pass "a cwd-less row is not_seen"; else fail "nocwd" "$DISCOVERY_JSON"; fi

echo "== no address: no watch, and said so =="
ST="$TMP/staging-noaddr"
mkdir -p "$ST"
start_discovery_watch "" "$ST" "$ST/cwd" 2>/dev/null
if [[ -z "$DISCOVERY_WATCH_PID" ]] && jq -e '.status == "no_address" and .discovery_ms == null' <<<"$DISCOVERY_JSON" >/dev/null; then
  pass "an empty address starts nothing and reports no_address"
else
  fail "no address" "pid=$DISCOVERY_WATCH_PID $DISCOVERY_JSON"
fi

# ─── the rig's own composition, under the rig's own shell options ──────────
# run-cell.sh runs `set -euo pipefail`; everything above runs without -e. This
# replays run-cell.sh's call sequence in a child under -euo pipefail, against a
# real capture and a stub daemon, for each way a run can end: a background job
# reaped by `wait`, an empty `grep`/`jq` under pipefail or a false `(( ))` would
# abort the rig here, after the driver and before the manifest. The order of
# those calls in the shipped run-cell.sh is checked first, so this composition
# cannot drift from the one that runs.
echo "== run-cell.sh calls the lib in the order this composition replays =="
RUN_CELL="$ROOT/tools/onboarding-factory/scripts/run-cell.sh"
order=""
for needle in \
  'start_ui_capture "$ONBOARD_BIND" "$STAGING" || exit 1' \
  'start_discovery_watch "$ONBOARD_BIND" "$STAGING" "${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"' \
  '# BEGIN driver_pid_capture' \
  '# END driver_teardown_gate' \
  'stop_discovery_watch' \
  'stop_ui_capture' \
  "# Flush the daemon's recorder before we curate."; do
  n="$(grep -n -x -F -- "$needle" "$RUN_CELL" | cut -d: -f1)"
  [[ "$(grep -c -x -F -- "$needle" "$RUN_CELL")" == "1" ]] || n="missing-or-repeated"
  order="$order $n"
done
if [[ "$order" != *missing* ]] && [[ "$(tr ' ' '\n' <<<"$order" | sed '/^$/d')" == "$(tr ' ' '\n' <<<"$order" | sed '/^$/d' | sort -n)" ]]; then
  pass "each call appears once, in order (lines$order)"
else
  fail "rig order" "line numbers:$order"
fi

cat > "$TMP/rig-compose.sh" <<'RIG'
#!/usr/bin/env bash
set -euo pipefail
# <lib> <bind> <staging> <cwd> [<server-pid-to-kill-before-the-stops>]
source "$1"
BIND="$2" STAGING="$3" CWD="$4" KILL_SERVER="${5:-}"
start_ui_capture "$BIND" "$STAGING" || {
  # run-cell-multi.sh's refusal: an ERROR manifest carrying the fragment.
  jq -n --argjson visibility "$(visibility_manifest_json)" \
    '{verdict: "ERROR", error: "ui_capture_unready"} + $visibility' > "$STAGING/run-manifest.json"
  echo REFUSED
  exit 7
}
start_discovery_watch "$BIND" "$STAGING" "$CWD"
sleep 1.2   # the driver
if [[ -n "$KILL_SERVER" ]]; then
  kill "$KILL_SERVER"
  for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
    kill -0 "$UI_CAPTURE_PID" 2>/dev/null || break
    sleep 0.25
  done
fi
stop_discovery_watch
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
# compose <name> <bind> [kill-pid] — run the composition; sets COMPOSE_RC,
# COMPOSE_OUT, COMPOSE_ERR and COMPOSE_MANIFEST.
compose() {
  local name="$1" bind="$2" kill_pid="${3:-}"
  ST="$TMP/compose-$name"
  mkdir -p "$ST"
  COMPOSE_RC=0
  COMPOSE_OUT="$(PATH="$STUBS:$PATH" UI_CAPTURE_READY_TIMEOUT_S=3 IRRLICHT_ONBOARD_DISCOVERY_WARN_S=10 \
    bash "$TMP/rig-compose.sh" "$DIR/daemon-visibility.sh" "$bind" "$ST" "$ST/cwd" "$kill_pid" 2>"$ST/err")" || COMPOSE_RC=$?
  COMPOSE_ERR="$(cat "$ST/err")"
  COMPOSE_MANIFEST="$(cat "$ST/run-manifest.json" 2>/dev/null || echo '{}')"
}

echo "== composition: session seen, capture stopped =="
printf '%s\n' '{"type":"session_updated","n":1}' '{"type":"session_updated","n":2}' > "$TMP/frames-two"
start_stub seen "$TMP/frames-two"
fake_daemon compose-seen "$(snapshot "$(row "$SID" "$CANON/compose-seen/cwd")")"
compose seen "$STUB_BIND"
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
compose early "$STUB_BIND" "$STUB_PID"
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
compose none "$STUB_BIND"
kill "$STUB_PID" 2>/dev/null; wait "$STUB_PID" 2>/dev/null
if [[ "$COMPOSE_RC" == "0" && "$COMPOSE_OUT" == *COMPOSED* ]] &&
   jq -e '.ui_capture.status == "stopped" and .ui_capture.frames == 0 and .ui_capture.stamped == 0' <<<"$COMPOSE_MANIFEST" >/dev/null &&
   [[ "$COMPOSE_ERR" == *"received no frame at all"* ]]; then
  pass "an empty capture reaches the manifest as frames 0, with a warning"
else
  fail "compose none" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
fi

echo "== composition: no daemon address =="
compose noaddr ""
if [[ "$COMPOSE_RC" == "7" && "$COMPOSE_OUT" == REFUSED ]] &&
   jq -e '.error == "ui_capture_unready" and .ui_capture.status == "unready" and .ui_capture.start_rc == 1' <<<"$COMPOSE_MANIFEST" >/dev/null; then
  pass "the rig refuses through its own branch, and the fragment says unready"
else
  fail "compose noaddr" "rc=$COMPOSE_RC out=[$COMPOSE_OUT] manifest=$COMPOSE_MANIFEST err=[$COMPOSE_ERR]"
fi

# ─── the capture stays off the promote allow-list ──────────────────────────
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

echo
if [[ $fails -eq 0 ]]; then
  echo "daemon-visibility_test: ALL PASS"
else
  echo "daemon-visibility_test: $fails FAILED" >&2
  exit 1
fi
