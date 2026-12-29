#!/usr/bin/env bash
# kiro-ide-driver_test.sh — the kiro-ide driver and its chat.mjs, end to end
# against a stand-in app (#2192). No Kiro, no account, no credits.
#
# The stand-in is a node program inside a Kiro.app of this test's own. It
# answers the DevTools protocol the way Kiro 1.7.76 does: port file, targets,
# two execution contexts, a page the driver's real expressions run against. It
# starts helper processes that carry its user-data-dir, and writes the session
# store. What it does wrong is set per case in $HOME/stand-in.json, because the
# driver hands it no other environment.
#
# A second stand-in, the "foreign" one, plays the operator's own Kiro. It runs
# through every case, and the last check is that it still does.
#
#   KIRO_IDE_DRIVER_TEST_ONLY=<section>   run one section (the mutation suite's)

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/../../../.." && pwd)"
DRIVER="$ROOT/replaydata/agents/kiro-ide/driver-interactive.sh"
ONLY="${KIRO_IDE_DRIVER_TEST_ONLY:-}"

for tool in node jq curl perl; do
  command -v "$tool" >/dev/null || { echo "kiro-ide-driver_test: $tool is not on PATH, so this test cannot run" >&2; exit 1; }
done
[[ -x "$DRIVER" ]] || { echo "kiro-ide-driver_test: no driver at $DRIVER" >&2; exit 1; }

fails=0; SECTIONS_RUN=0; SKIPPING=0
CASE=""; RC=""; REASON=""; OUT=""   # set by end_case
section() { # <key> <title>
  if [[ -n "$ONLY" && "$1" != "$ONLY" ]]; then SKIPPING=1; return 0; fi
  SKIPPING=0; SECTIONS_RUN=$((SECTIONS_RUN + 1)); echo "== $2 =="
}
pass() { (( SKIPPING )) || echo "  PASS: $1"; return 0; }
fail() { (( SKIPPING )) && return 0; echo "  FAIL: $1 — $2"; fails=$((fails + 1)); return 0; }
assert_eq() { if [[ "$3" == "$2" ]]; then pass "$1"; else fail "$1" "expected [$2] got [$3]"; fi; }   # label want got
assert_has() { case "$3" in *"$2"*) pass "$1" ;; *) fail "$1" "wanted to find [$2] in: ${3:0:700}" ;; esac; }

TMP="$(mktemp -d)"; TMP="$(cd "$TMP" && pwd -P)"
cleanup() {
  local f p
  # Only pids the stand-ins wrote down themselves, and only while they still
  # are one of them: every stand-in's command line names a file under $TMP.
  for f in "$TMP"/*/home/stand-in.pids; do
    [[ -f "$f" ]] || continue
    while IFS= read -r p; do is_stand_in "$p" && kill -9 "$p" 2>/dev/null; done < "$f"
    # What a driver under mutation did not remove: its own directories in /tmp.
    while IFS= read -r p; do [[ "$p" != /tmp/irr-kiro.* ]] || rm -rf "$p"; done < "$(dirname "$f")/stand-in.dirs"
  done
  rm -rf "$TMP"
}
is_stand_in() { [[ "$(ps -ww -o command= -p "$1" 2>/dev/null)" == *"$TMP/stand-in.mjs"* ]]; }
trap cleanup EXIT

# ─── the stand-in app ────────────────────────────────────────────────────────
cat > "$TMP/stand-in.mjs" <<'MJS'
import { spawn } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { appendFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request } from "node:http";
import { join } from "node:path";
import vm from "node:vm";

const flag = (n) => process.argv.find((a) => a.startsWith(`--${n}=`))?.slice(n.length + 3);
const data = flag("user-data-dir");
const home = process.env.HOME;
const note = () => appendFileSync(join(home, "stand-in.pids"), `${process.pid}\n`);
setTimeout(() => process.exit(9), 300_000).unref(); // never outlives the test by much

const mode = { quit: "clean", ...JSON.parse(readFileSync(join(home, "stand-in.json"), "utf8")) };
if (flag("type") || flag("database")) {
  // A helper process. It ends when its app tells it to, or by KILL.
  note();
  process.on("SIGTERM", () => { if (mode.quit === "clean") process.exit(0); });
  setInterval(() => {}, 1000);
} else {
  note();
  writeFileSync(join(home, "stand-in.env"), Object.entries(process.env).map(([k, v]) => `${k}=${v}`).join("\n"));
  writeFileSync(join(home, "stand-in.argv"), process.argv.slice(2).join("\n"));
  appendFileSync(join(home, "stand-in.dirs"), `${flag("user-data-dir")}\n`); // one line per start
  const starts = readFileSync(join(home, "stand-in.dirs"), "utf8").trim().split("\n").length;
  if (mode.start === "dies" || (mode.start === "dies the second time" && starts === 2)) process.exit(7);
  const self = process.argv[1];
  const helpers = [
    spawn(process.execPath, [self, "--type=renderer", `--user-data-dir=${data}`], { stdio: "ignore" }),
    spawn(process.execPath, [self, `--database=${data}/Crashpad`], { stdio: "ignore", detached: true }),
  ];
  process.on("SIGTERM", () => {
    if (mode.quit === "never") return;
    if (mode.quit === "clean") helpers.forEach((h) => h.kill("SIGTERM"));
    setTimeout(() => process.exit(0), 100);
  });

  // The chats. Each has a tab with its session id, and a lease from the start on.
  const store = process.env.KIRO_HOME;
  const lease = (id) => join(store, "session-leases", `${id}.lease`);
  const chats = [];
  let shown;
  const openChat = () => {
    const id = `sess_${randomUUID()}`;
    if (mode.lease !== "none") {
      mkdirSync(join(store, "session-leases"), { recursive: true });
      writeFileSync(lease(id), JSON.stringify({ pid: process.pid, clientName: "kiro-ide" }));
    }
    shown = { id, dir: "", turns: 0, dataset: mode.tab === "no id" ? {} : { sessionId: id }, click() { if (mode.tab !== "stuck") shown = this; } };
    chats.push(shown);
  };
  openChat();
  process.on("exit", () => { if (mode.lease !== "stays") chats.forEach((c) => rmSync(lease(c.id), { force: true })); });

  // The page. The driver's own expressions run against it.
  const newSession = { click() { if (mode.newSession !== "ignored") openChat(); } };
  const editor = { innerText: "", focused: false, focus() { this.focused = true; } };
  let open = false;
  const button = { innerText: "Auto", click() { open = !open; } };
  const options = (mode.menu ?? [["Auto", "1x Credit"], ["Large", "1.3x Credit"], ["Small", "0.05x Credit"], ["Medium", "0.4x Credit"]])
    .map(([name, rate], i) => ({
      id: `option-${i}`,
      querySelector: (s) => ({ innerText: s === ".chat-input-popup-option-name" ? name : s === ".kiro-model-panel-option-rate" ? rate : "" }),
      click() { open = false; if (mode.click !== "ignored") button.innerText = name; },
    }));
  const chatDocument = {
    querySelector: (s) => {
      if (s === ".ProseMirror") return editor;
      if (s === "button.model-selector-trigger") return mode.signedIn === false ? null : button;
      if (s === 'button[aria-label="New session"]') return newSession;
      if (s === "[role=tab][aria-selected=true]") return shown;
      const id = /^\[role=tab\]\[data-session-id="(.*)"\]$/.exec(s)?.[1];
      return chats.find((c) => c.id === id) ?? null;
    },
    querySelectorAll: (s) => (s === "[role=option]" && open ? options : []),
    getElementById: (id) => options.find((o) => open && o.id === id) ?? null,
  };
  const emptyDocument = { querySelector: () => null, querySelectorAll: () => [], getElementById: () => null };
  const contexts = [emptyDocument, mode.chat === "missing" ? emptyDocument : chatDocument].map((document) => vm.createContext({ document }));

  // The store, one directory per chat, as Kiro lays it out.
  const submit = () => {
    if (mode.enter === "ignored") return;
    const text = editor.innerText;
    const chat = shown;
    editor.innerText = "";
    chat.turns += 1;
    if (!chat.dir) {
      chat.dir = join(store, "sessions", "0123456789abcdef", chat.id);
      mkdirSync(chat.dir, { recursive: true });
    }
    const row = (payload) => appendFileSync(join(chat.dir, "messages.jsonl"), JSON.stringify({ id: randomUUID(), timestamp: new Date().toISOString(), payload }) + "\n");
    row({ type: "user", content: text });
    row({ type: "turn_start" });
    if (mode.turn === "never ends") return;
    const end = (stopReason) => row({ type: "turn_end", stopReason });
    if (mode.turn === "needs the network") { callModel(() => end("end_turn"), () => end("error")); return; }
    setTimeout(() => {
      row({ type: "assistant", content: "ok" });
      end(mode.turn ?? "end_turn");
    }, chat.turns * 700);
  };
  // callModel holds a connection through the proxy the app was given, and tells
  // how it ended. The other end of it is $HOME/upstream.
  const callModel = (answered, failed) => {
    const proxy = new URL(flag("proxy-server") ?? "http://127.0.0.1:1");
    const call = request({ host: proxy.hostname, port: proxy.port, method: "CONNECT", path: readFileSync(join(home, "upstream"), "utf8").trim() });
    call.on("connect", (_, socket) => {
      socket.on("data", (d) => { if (String(d).includes("answer")) answered(); }).on("error", () => {}).on("close", failed);
      socket.write("prompt\n");
    }).on("error", failed).end();
  };

  const answer = (method, params, event) => {
    if (method === "Runtime.enable") contexts.forEach((_, i) => event("Runtime.executionContextCreated", { context: { id: i + 1 } }));
    if (method === "Runtime.evaluate") return { result: { value: vm.runInContext(params.expression, contexts[params.contextId - 1]) } };
    if (method === "Input.insertText" && editor.focused) editor.innerText += mode.typing === "cut short" ? params.text.slice(0, 5) : params.text;
    if (method === "Input.dispatchKeyEvent" && params.type === "keyDown" && params.text === "\r") submit();
    return {};
  };

  const server = createServer((req, res) => {
    if (mode.port === "silent") return; // accepts, never answers
    if (mode.port === "no list" && req.url === "/json/list") return;
    const port = server.address().port;
    res.end(JSON.stringify(req.url === "/json/list" ? [
      { type: "page", url: "vscode-file://workbench", webSocketDebuggerUrl: `ws://127.0.0.1:${port}/page` },
      { type: "iframe", url: "vscode-webview://stand-in/index.html", webSocketDebuggerUrl: `ws://127.0.0.1:${port}/chat` },
    ] : {}));
  });
  const frame = (o) => {
    const p = Buffer.from(JSON.stringify(o));
    return Buffer.concat([p.length < 126 ? Buffer.from([0x81, p.length]) : Buffer.from([0x81, 126, p.length >> 8, p.length & 255]), p]);
  };
  server.on("upgrade", (req, socket) => {
    const accept = createHash("sha1").update(req.headers["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest("base64");
    socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
    socket.on("error", () => {});
    let buf = Buffer.alloc(0);
    socket.on("data", (b) => {
      buf = Buffer.concat([buf, b]);
      for (;;) {
        if (buf.length < 2) return;
        let len = buf[1] & 127, at = 2;
        if (len === 126) { if (buf.length < 4) return; len = buf.readUInt16BE(2); at = 4; }
        if (buf.length < at + 4 + len) return;
        const mask = buf.subarray(at, at + 4);
        const body = Buffer.from(buf.subarray(at + 4, at + 4 + len)).map((x, i) => x ^ mask[i % 4]);
        const op = buf[0] & 15;
        buf = buf.subarray(at + 4 + len);
        if (op === 8) { socket.end(); return; }
        const { id, method, params } = JSON.parse(body.toString());
        const result = answer(method, params, (m, p) => socket.write(frame({ method: m, params: p })));
        socket.write(frame({ id, result }));
      }
    });
  });
  server.listen(0, "127.0.0.1", () => {
    if (!existsSync(data)) mkdirSync(data, { recursive: true });
    writeFileSync(join(data, "DevToolsActivePort"), `${server.address().port}\n/devtools/browser/stand-in`);
  });
}
MJS

# A PATH with the tools the driver needs and no `kiro`, and one with it. The
# launcher is a link into the app, as the real one is.
TOOLS="$TMP/tools"; WITH_KIRO="$TMP/with-kiro"
mkdir -p "$TOOLS" "$WITH_KIRO"
for tool in node jq curl; do ln -s "$(command -v "$tool")" "$TOOLS/$tool"; done
make_app() { # <dir>
  mkdir -p "$1/Kiro.app/Contents/MacOS" "$1/Kiro.app/Contents/Resources/app/bin"
  printf '#!/bin/bash\nexec "%s" "%s" "$@"\n' "$TOOLS/node" "$TMP/stand-in.mjs" > "$1/Kiro.app/Contents/MacOS/Kiro"
  printf '#!/bin/bash\necho 1.7.76\n' > "$1/Kiro.app/Contents/Resources/app/bin/code"
  chmod +x "$1/Kiro.app/Contents/MacOS/Kiro" "$1/Kiro.app/Contents/Resources/app/bin/code"
}
make_app "$TMP/apps"
ln -s "$TMP/apps/Kiro.app/Contents/Resources/app/bin/code" "$WITH_KIRO/kiro"

# How long one case may take. The mutation suite shortens it, for the mutations
# that take a deadline away.
WATCHDOG_S="${KIRO_IDE_DRIVER_TEST_WATCHDOG_S:-60}"
TURN='[{"type":"send","text":"Reply with ok"},{"type":"wait_turn"}]'

# start_case <name> <stand-in settings> <timeout-s> <script> [VAR=value …]
#   starts the driver as a job of its own. A section starts its cases together
#   and then judges them one by one. perl gives the driver an ordinary SIGINT:
#   run in the background, this test inherits an ignored one, and bash cannot
#   trap a signal that was ignored when it started.
start_case() {
  (( SKIPPING )) && return 0
  CASE="$TMP/$1"
  mkdir -p "$CASE/home" "$CASE/staging"
  printf '%s' "$2" > "$CASE/home/stand-in.json"
  local timeout="$3" script="$4"; shift 4
  env -i HOME="$CASE/home" PATH="$WITH_KIRO:$TOOLS:/usr/bin:/bin" TMPDIR="$TMP" USER="${USER:-u}" \
    KIRO_HOME="$CASE/kiro-home" FACTORY_TOKEN=stand-in-secret KIRO_API_KEY=stand-in-secret ELECTRON_RUN_AS_NODE=1 \
    KIRO_QUIT_WAIT_S=4 "$@" \
perl -e '$SIG{INT} = "DEFAULT"; exec @ARGV' "${CASE_DRIVER:-$DRIVER}" "$CASE/staging" unused "$timeout" /nonexistent "$script" > "$CASE/out" 2>&1 &
  echo $! > "$CASE/driver.pid"
}
# end_case <name> waits for it and sets CASE, RC, REASON and OUT.
end_case() {
  (( SKIPPING )) && return 0
  local t=0 pid
  CASE="$TMP/$1"
  pid="$(cat "$CASE/driver.pid")"
  while kill -0 "$pid" 2>/dev/null; do
    if (( t >= WATCHDOG_S * 10 )); then kill -9 "$pid"; echo "WATCHDOG: the driver did not end within ${WATCHDOG_S} s" >> "$CASE/out"; break; fi
    sleep 0.1; t=$((t + 1))
  done
  wait "$pid" 2>/dev/null; RC=$?
  REASON="$(cat "$CASE/staging/driver.exit-reason" 2>/dev/null || echo "none written")"
  OUT="$(cat "$CASE/out")"
}
run_case() { start_case "$@"; end_case "$1"; }

nothing_started() { if [[ ! -e "$CASE/home/stand-in.pids" ]]; then pass "$1: no app was started"; else fail "$1: no app was started" "$(cat "$CASE/home/stand-in.pids")"; fi; }
app_is_gone() { # <label>
  (( SKIPPING )) && return 0
  local p alive=""
  [[ -s "$CASE/home/stand-in.pids" ]] || { fail "$1: the app is gone" "it never started, so there was nothing to end"; return 0; }
  while IFS= read -r p; do is_stand_in "$p" && alive+="$p "; done < "$CASE/home/stand-in.pids"
  assert_eq "$1: the app and its helpers are gone" "" "$alive"
}
# end_refused <case> <label> <reason fragment> is for a run that has to fail after
# its app was started: the app must be gone too.
end_refused() { end_case "$1"; refused "$2" "$3"; app_is_gone "$2"; }
refused() { # <label> <reason fragment>
  assert_eq "$1: exit code" 2 "$RC"
  assert_eq "$1: exit reason" "nonzero(2)" "$REASON"
  assert_has "$1: says why" "$2" "$OUT"
}

# ─── the operator's own Kiro ─────────────────────────────────────────────────
mkdir -p "$TMP/foreign/home"
echo '{}' > "$TMP/foreign/home/stand-in.json"
env -i HOME="$TMP/foreign/home" PATH=/usr/bin:/bin KIRO_HOME="$TMP/foreign/kiro-home" \
  "$TMP/apps/Kiro.app/Contents/MacOS/Kiro" --user-data-dir="$TMP/foreign/data" &
disown
t=0
while [[ ! -s "$TMP/foreign/data/DevToolsActivePort" || "$(wc -l < "$TMP/foreign/home/stand-in.pids" 2>/dev/null || echo 0)" -lt 3 ]]; do
  (( t < 300 )) || { echo "kiro-ide-driver_test: the foreign stand-in did not start within 30 s, so this test cannot run" >&2; exit 1; }
  sleep 0.1; t=$((t + 1))
done

# ─── cases ───────────────────────────────────────────────────────────────────
section ok "a run of two turns"
run_case ok '{}' 60 '[{"type":"send","text":"Reply with ok"},{"type":"wait_turn"},{"type":"send","text":"Once more"},{"type":"wait_turn"}]' \
  IRRLICHT_ONBOARD_CWD="$TMP/ok/project"
if (( ! SKIPPING )); then
  T="$(cat "$CASE/staging/transcript.path" 2>/dev/null)"
  assert_eq "exit code" 0 "$RC"
  assert_eq "exit reason" ok "$REASON"
  assert_eq "the transcript is the session file under KIRO_HOME" "$CASE/kiro-home/sessions/0123456789abcdef/$(cat "$CASE/staging/session.uuid")/messages.jsonl" "$T"
  assert_eq "both turns ended before the app was" 2 "$(grep -c '"turn_end"' "$T")"
  assert_eq "both prompts arrived as written" "Reply with ok|Once more|" "$(jq -r 'select(.payload.type == "user") | .payload.content' "$T" | tr '\n' '|')"
  assert_has "the cheapest model was taken" "model: Small, credit factor 0.05" "$OUT"
  ENVIRON="$(cat "$CASE/home/stand-in.env")"
  ARGV="$(cat "$CASE/home/stand-in.argv")"
  DATA="$(sed -n 's/^--user-data-dir=//p' <<< "$ARGV")"
  assert_has "the app got the isolated store" "KIRO_HOME=$CASE/kiro-home" "$ENVIRON"
  assert_eq "the app got no token, no API key, no Electron switch" "" "$(grep -E 'stand-in-secret|ELECTRON' <<< "$ENVIRON")"
  assert_has "the app does not fetch the login shell's environment" "VSCODE_CLI=1" "$ENVIRON"
  assert_has "the recently-opened list is the run's own" "--shared-data-dir=$DATA/" "$ARGV"
  assert_has "the extensions are the run's own" "--extensions-dir=$DATA/" "$ARGV"
  assert_has "the app may not update itself" "--disable-updates" "$ARGV"
  assert_eq "a recipe that cuts nothing runs without a proxy" "" "$(grep proxy-server <<< "$ARGV")"
  assert_has "the app opened the run's workspace" "$TMP/ok/project" "$ARGV"
  if [[ -n "$DATA" && ! -e "$DATA" ]]; then pass "the user-data-dir is removed"; else fail "the user-data-dir is removed" "[$DATA] is still there"; fi
fi
app_is_gone "after a good run"

section preconditions "refused before any app is started"
run_case no-kiro '{}' 30 "$TURN" PATH="$TOOLS:/usr/bin:/bin"
refused "no kiro command" "Kiro IDE is missing"; nothing_started "no kiro command"
(( SKIPPING )) || { mkdir -p "$TMP/other-kiro"; printf '#!/bin/bash\n' > "$TMP/other-kiro/kiro"; chmod +x "$TMP/other-kiro/kiro"; }
run_case other-kiro-case '{}' 30 "$TURN" PATH="$TMP/other-kiro:$TOOLS:/usr/bin:/bin"
refused "a kiro that is no app" "not inside a Kiro.app"; nothing_started "a kiro that is no app"
(( SKIPPING )) || { make_app "$TMP/half-app"; rm "$TMP/half-app/Kiro.app/Contents/MacOS/Kiro"; mkdir -p "$TMP/half-kiro"; ln -s "$TMP/half-app/Kiro.app/Contents/Resources/app/bin/code" "$TMP/half-kiro/kiro"; }
run_case half-app-case '{}' 30 "$TURN" PATH="$TMP/half-kiro:$TOOLS:/usr/bin:/bin"
refused "an app without its program" "no executable at"; nothing_started "an app without its program"
run_case old-node '{}' 30 "$TURN" NODE_OPTIONS=--no-experimental-websocket
refused "a node without a WebSocket" "with a WebSocket of its own"; nothing_started "a node without a WebSocket"
run_case no-home '{}' 30 "$TURN" KIRO_HOME=
refused "no KIRO_HOME" "KIRO_HOME is not set"; nothing_started "no KIRO_HOME"
run_case real-home '{}' 30 "$TURN" KIRO_HOME="$TMP/real-home/home/.kiro"
refused "the operator's own store" "KIRO_HOME is the real ~/.kiro"; nothing_started "the operator's own store"

section start "refused when the app does not get ready"
# Each case also shortens the wait it falls into once its guard is taken away.
start_case dies '{"start":"dies"}' 30 "$TURN" KIRO_PORT_WAIT_S=8
start_case silent '{"port":"silent"}' 40 "$TURN" KIRO_PORT_WAIT_S=4 KIRO_CHAT_WAIT_S=2
start_case no-chat '{"chat":"missing"}' 40 "$TURN" KIRO_CHAT_WAIT_S=3 KIRO_MODEL_WAIT_S=1
start_case signed-out '{"signedIn":false}' 40 "$TURN" KIRO_MODEL_WAIT_S=2
start_case run-deadline '{"port":"silent"}' 3 "$TURN" KIRO_PORT_WAIT_S=999
start_case no-list '{"port":"no list"}' 40 "$TURN" KIRO_CHAT_WAIT_S=3 KIRO_CALL_LIMIT_MS=2000
end_case run-deadline; refused "the run's own deadline ends a longer wait" "DevTools port of Kiro did not answer"
end_refused no-list "a page list that never comes" "the chat editor was not found"
end_case dies;       refused "the app ends at once" "Kiro ended during start"
end_refused silent "a port that does not answer" "DevTools port of Kiro did not answer"
end_refused no-chat "no chat editor" "the chat editor was not found"
end_refused signed-out "signed out" "nobody is signed in to Kiro IDE"

section model "refused when no model can be chosen"
start_case no-prices '{"menu":[["Auto","free for now"],["Small",""]]}' 40 "$TURN"
start_case click-ignored '{"click":"ignored"}' 40 "$TURN"
end_refused no-prices "a menu without prices" "none with a readable credit factor"
end_refused click-ignored "a choice that does not take" 'the menu button still says "Auto"'

section turn "a turn that goes wrong"
start_case enter-ignored '{"enter":"ignored"}' 40 "$TURN"
start_case endless '{"turn":"never ends"}' 9 "$TURN"
start_case broken-off '{"turn":"error"}' 40 "$TURN"
start_case cut-short '{"typing":"cut short"}' 40 "$TURN"
end_refused cut-short "a prompt that arrives cut short" "did not arrive in the chat editor"
end_refused enter-ignored "a prompt that is not sent" "Enter did not send the prompt"
end_refused broken-off "a turn that ended without an answer" 'the turn ended with "error"'
end_case endless
if (( ! SKIPPING )); then
  assert_eq "a turn that never ends: exit code" 124 "$RC"
  assert_eq "a turn that never ends: exit reason" timeout "$REASON"
  assert_has "a turn that never ends: says why" "the turn did not end in time" "$OUT"
fi
app_is_gone "a turn that never ends"

prompts() { jq -r 'select(.payload.type == "user") | .payload.content' "$1" 2>/dev/null | tr '\n' '|'; }
nth() { sed -n "$1p" "$CASE/staging/$2" 2>/dev/null; }   # <line> <staging file>

section chats "two chats in one window"
say_turn() { printf '{"type":"send","text":"%s"%s},{"type":"wait_turn"}' "$1" "${2:-}"; }
TWO="[$(say_turn one),{\"type\":\"start_session\"},$(say_turn two),$(say_turn three ',"session":1')]"
start_case two-chats '{}' 15 "$TWO"
start_case more-in-two '{}' 15 "[$(say_turn one),{\"type\":\"start_session\"},$(say_turn two),$(say_turn three)]"
start_case tab-stuck '{"tab":"stuck"}' 40 '[{"type":"start_session"},{"type":"send","text":"one","session":1}]'
start_case new-ignored '{"newSession":"ignored"}' 40 '[{"type":"start_session"}]'
start_case tab-without-id '{"tab":"no id"}' 40 "$TURN"
start_case chat-two-of-one '{}' 40 "[$(say_turn one),$(say_turn two ',"session":2')]"
end_case two-chats
if (( ! SKIPPING )); then
  assert_eq "two chats: exit code" 0 "$RC"
  assert_eq "two chats: the first one got the first and the third prompt" "one|three|" "$(prompts "$(nth 1 transcript.paths)")"
  assert_eq "two chats: the second one got its own" "two|" "$(prompts "$(nth 2 transcript.paths)")"
  assert_eq "two chats: the third prompt waited for the second chat's answer" "true" "$(cat "$(nth 1 transcript.paths)" "$(nth 2 transcript.paths)" |
    jq -s '(map(select(.payload.content == "three"))[0].timestamp) > (map(select(.payload.type == "turn_end"))[-1].timestamp)')"
  assert_eq "two chats: the first is the run's primary one" "$(nth 1 session.uuids) $(nth 1 transcript.paths)" "$(nth 1 session.uuid) $(nth 1 transcript.path)"
  assert_eq "two chats: both got the cheapest model" 2 "$(grep -c 'model: Small, credit factor 0.05' <<< "$OUT")"
fi
app_is_gone "two chats"
end_case more-in-two
if (( ! SKIPPING )); then
  assert_eq "a second chat with more prompts than the first: both its turns ended" "0 2" "$RC $(jq -s 'map(select(.payload.type == "turn_end")) | length' "$(nth 2 transcript.paths)")"
fi
app_is_gone "a second chat with more prompts than the first"
end_refused tab-stuck "a tab that does not come to the front" "cannot be brought to the front"
end_refused new-ignored "a click on New session without effect" "no other chat came up"
end_refused tab-without-id "a tab without a session id" "no tab with a session id"
end_refused chat-two-of-one "a chat the run does not have" "there is no chat 2: this run has 1"

section ends "Kiro is quit, killed and started again"
AGAIN='{"type":"restart"}'
start_case three-ends '{}' 55 "[$(say_turn one),{\"type\":\"exit_clean\"},$AGAIN,$(say_turn two),{\"type\":\"sigkill\"},$AGAIN,{\"type\":\"send\",\"text\":\"three\"},{\"type\":\"sigkill\"}]"
start_case lease-stays '{"lease":"stays"}' 40 "[$(say_turn one),{\"type\":\"exit_clean\"}]"
start_case lease-none '{"lease":"none"}' 40 "[$(say_turn one),{\"type\":\"exit_clean\"}]"
start_case no-quit '{"quit":"never"}' 40 "[$(say_turn one),{\"type\":\"exit_clean\"}]" KIRO_QUIT_WAIT_S=1
start_case restart-early '{}' 40 "[$(say_turn one),$AGAIN]"
start_case restart-dies '{"start":"dies the second time"}' 40 "[$(say_turn one),{\"type\":\"sigkill\"},$AGAIN]"
start_case wait-late '{"turn":"never ends"}' 15 '[{"type":"send","text":"one"},{"type":"sigkill"},{"type":"wait_turn"}]'
start_case send-late '{}' 40 "[$(say_turn one),{\"type\":\"sigkill\"},$(say_turn two)]"
end_case three-ends
if (( ! SKIPPING )); then
  assert_eq "three ends: exit code" 0 "$RC"
  assert_eq "three ends: a chat of its own for each start" "one|two|three|" "$(for i in 1 2 3; do prompts "$(nth $i transcript.paths)"; done)"
  assert_eq "three ends: the last turn was cut off by the kill" "1 1 0" "$(for i in 1 2 3; do grep -c '"turn_end"' "$(nth $i transcript.paths)"; done | xargs)"
  assert_eq "three ends: the quit took its lease with it, the kills did not" "1 2" \
    "$(grep -c 'quit and removed its lease' <<< "$OUT") $(grep -c 'its lease is still there' <<< "$OUT")"
fi
app_is_gone "three ends"
end_refused lease-stays "a quit that leaves the lease" "its lease is not"
end_refused lease-none "a quit without a lease to look at" "no lease before the quit"
end_refused no-quit "a quit that needs a KILL" "did not quit by itself"
end_refused restart-early "a restart beside a running Kiro" "still runs"
end_refused send-late "a prompt after the kill" "send without a running Kiro"
end_refused wait-late "a wait after the kill" "wait_turn without a running Kiro"
end_refused restart-dies "a restart that fails" "Kiro ended during start"
(( SKIPPING )) || assert_eq "a restart that fails: the chat before it is kept" "one|" "$(prompts "$(nth 1 transcript.paths)")"

section network "the network is cut in the middle of a turn"
# upstream <seconds> starts the far end of the model call: it answers a prompt
# after that time and keeps the connection. Its address goes into the case's home.
cat > "$TMP/upstream.mjs" <<'MJS'
import { createServer } from "node:net";
import { writeFileSync } from "node:fs";
const [, , wait, file] = process.argv;
const s = createServer((c) => c.on("error", () => {}).on("data", (d) => { if (String(d) === "prompt\n") setTimeout(() => c.write("answer\n"), wait * 1000); }));
s.listen(0, "127.0.0.1", () => writeFileSync(file, `127.0.0.1:${s.address().port}\n`));
setTimeout(() => process.exit(0), 120_000);
MJS
UPSTREAMS=""
upstream() { # <case> <seconds>
  (( SKIPPING )) && return 0
  local t=0
  mkdir -p "$TMP/$1/home"
  node "$TMP/upstream.mjs" "$2" "$TMP/$1/home/upstream" & UPSTREAMS+=" $!"
  until [[ -s "$TMP/$1/home/upstream" ]]; do
    (( t < 100 )) || { fail "$1" "the far end did not start, so nothing was tested"; return 0; }
    sleep 0.1; t=$((t + 1))
  done
}
CUT='{"type":"cut_network"}'
FAILS='{"type":"wait_turn","stop_reason":"error"}'
upstream cut 60; upstream too-late 0
start_case cut '{"turn":"needs the network"}' 40 "[{\"type\":\"send\",\"text\":\"one\"},{\"type\":\"sleep\",\"seconds\":1},$CUT,$FAILS]"
start_case too-late '{"turn":"needs the network"}' 40 "[$(say_turn one),$CUT,$FAILS]"
start_case failed-before '{"turn":"refused"}' 40 "[{\"type\":\"send\",\"text\":\"one\"},{\"type\":\"sleep\",\"seconds\":2},$CUT,$FAILS]"
start_case nothing-open '{"turn":"never ends"}' 40 "[{\"type\":\"send\",\"text\":\"one\"},$CUT]"
start_case no-turn '{}' 40 "[$CUT]"
start_case no-failure '{}' 40 "[{\"type\":\"send\",\"text\":\"one\"},$FAILS]"
end_case cut
if (( ! SKIPPING )); then
  assert_eq "cut: exit code" 0 "$RC"
  assert_eq "cut: the turn ended with the error the recipe names" error "$(jq -r 'select(.payload.type == "turn_end") | .payload.stopReason' "$(nth 1 transcript.path)")"
  assert_has "cut: the app was started behind the tunnel" "--proxy-server=http://127.0.0.1:$(cat "$CASE/staging/tunnel.port")" "$(cat "$CASE/home/stand-in.argv")"
  assert_eq "cut: the tunnel left its port and a count, nothing else" "tunnel.cut tunnel.port 1" "$(cd "$CASE/staging" && echo tunnel*) $(cat "$CASE/staging/tunnel.cut")"
  tunnels() { ps -axww -o command= | awk -v d="$CASE/staging/tunnel.port" 'index($0, d) && !/awk/ END { if (!NR) print "ps showed nothing" }'; }
  for _ in {1..50}; do [[ -n "$(tunnels)" ]] || break; sleep 0.1; done
  assert_eq "cut: the tunnel ends with the driver" "" "$(tunnels)"
fi
app_is_gone "cut"
end_refused too-late "a cut after the answer" "the turn was over before the cut"
end_refused failed-before "a cut after the turn had failed by itself" "the turn was over before the cut"
end_refused nothing-open "a cut of nothing" "Kiro had no connection open"
end_refused no-turn "a cut before any turn" "no turn has begun"
end_refused no-failure "an answer where a failure is expected" 'ended with "end_turn", and this recipe expects "error"'
# shellcheck disable=SC2086  # one pid per word
[[ -z "$UPSTREAMS" ]] || { kill $UPSTREAMS; wait $UPSTREAMS; } 2>/dev/null

section tunnel "tunnel.mjs on its own"
if (( ! SKIPPING )); then
  mkdir -p "$TMP/tunnel"
  cat > "$TMP/tunnel/try.mjs" <<'MJS'
import { spawn } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { connect, createServer } from "node:net";
const until = async (what, probe) => { for (let i = 0; i < 100; i++) { const v = await probe(); if (v) return v; await new Promise((r) => setTimeout(r, 50)); } throw new Error(`timed out: ${what}`); };
const far = createServer((c) => c.on("error", () => {}).pipe(c)).listen(0, "127.0.0.1");
await until("the far end", () => far.address());
// The tunnel's parent is a process that can be ended without ending this test.
const parent = spawn(process.execPath, ["-e", `
  const t = require("node:child_process").spawn(process.execPath, [${JSON.stringify(process.argv[2])}, "t.port", "t.cut"], { stdio: ["ignore", "pipe", "pipe"] });
  t.stdout.pipe(process.stdout); t.stderr.pipe(process.stdout); require("node:fs").writeFileSync("t.pid", String(t.pid)); setTimeout(() => process.exit(), 60000);`], { stdio: ["ignore", "pipe", "inherit"] });
const end = (p) => { try { process.kill(p, "SIGKILL"); } catch {} };
process.on("exit", () => { end(parent.pid); if (existsSync("t.pid")) end(Number(readFileSync("t.pid", "utf8"))); }); // whatever a mutated tunnel left
let printed = ""; parent.stdout.on("data", (d) => { printed += d; });
const port = Number(await until("the port file", () => existsSync("t.port") && readFileSync("t.port", "utf8")));
const pid = Number(readFileSync("t.pid", "utf8"));
const open = () => { const c = connect(port, "127.0.0.1"); const s = { c, got: "", closed: false }; c.on("data", (d) => { s.got += d; }).on("error", () => {}).on("close", () => { s.closed = true; }); return s; };
const plain = open(); plain.c.write("GET / HTTP/1.1\r\nHost: x\r\n\r\n");
await until("an answer to GET", () => plain.closed); console.log("GET:", plain.got.split("\r\n")[0]);
const s = open(); s.c.write(`CONNECT 127.0.0.1:${far.address().port} HT`);
await new Promise((r) => setTimeout(r, 100)); s.c.write("TP/1.1\r\nHost: x\r\n\r\nfirst");
await until("the first bytes back", () => s.got.endsWith("first")); s.c.write("+more");
await until("later bytes back", () => s.got.endsWith("first+more")); console.log("CONNECT:", s.got.split("\r\n")[0]);
const half = open(); half.c.write(`CONNECT 127.0.0.1:${far.address().port} HTTP/1.1\r\n`);
await new Promise((r) => setTimeout(r, 100)); process.kill(pid, "SIGUSR2");
await until("the open connection dropped", () => s.closed);
console.log("cut:", (await until("the count", () => existsSync("t.cut") && readFileSync("t.cut", "utf8"))).trim());
const late = open(); late.c.write(`CONNECT 127.0.0.1:${far.address().port} HTTP/1.1\r\n\r\n`);
await until("a later connection refused", () => late.closed); console.log("late:", JSON.stringify(late.got));
half.c.write("\r\n"); await until("a half-sent request refused", () => half.closed); console.log("half:", JSON.stringify(half.got));
console.log("printed:", JSON.stringify(printed));
parent.kill("SIGKILL");
await until("the end of the tunnel", () => { try { process.kill(pid, 0); return false; } catch { return true; } });
console.log("ended with its parent"); process.exit(0);
MJS
  OUT="$(cd "$TMP/tunnel" && node try.mjs "$ROOT/replaydata/agents/kiro-ide/tunnel.mjs" 2>&1)"
  assert_eq "it takes CONNECT only" "GET: HTTP/1.1 405 Method Not Allowed" "$(grep '^GET' <<< "$OUT")"
  assert_eq "it hands bytes on, both ways, and a head in two parts" "CONNECT: HTTP/1.1 200 Connection Established" "$(grep '^CONNECT' <<< "$OUT")"
  assert_eq "a cut drops what is open and counts it" "cut: 1" "$(grep '^cut' <<< "$OUT")"
  assert_eq "after the cut nothing gets through" 'late: ""' "$(grep '^late' <<< "$OUT")"
  assert_eq "nor does a request that was half sent" 'half: ""' "$(grep '^half' <<< "$OUT")"
  assert_eq "it prints nothing" 'printed: ""' "$(grep '^printed' <<< "$OUT")"
  assert_has "it ends with its parent" "ended with its parent" "$OUT"
fi

section seed "a file for the workspace"
start_case seeded '{}' 40 "[{\"type\":\"seed_instruction\",\"path\":\"note.txt\",\"text\":\"one\\ntwo\\n\"},$(say_turn one)]"
start_case seed-above '{}' 40 "[{\"type\":\"seed_instruction\",\"path\":\"../note.txt\",\"text\":\"one\"},$(say_turn one)]"
start_case seed-no-dir '{}' 40 "[{\"type\":\"seed_instruction\",\"path\":\"no/note.txt\",\"text\":\"one\"},$(say_turn one)]"
end_case seeded; (( SKIPPING )) || assert_eq "it is there as written" "0:one two" "$RC:$(xargs < "$CASE/staging/cwd/note.txt")"
end_case seed-above;  refused "a file above the workspace" "only inside the workspace"
if [[ -e "$TMP/seed-above/staging/note.txt" ]]; then fail "a file above the workspace: not written" "it is there"; fi
end_case seed-no-dir; refused "a file that cannot be written" "could not write no/note.txt"

section script "a script that cannot be driven"
start_case unknown-step '{}' 40 '[{"type":"dance"}]'
start_case wait-first '{}' 40 '[{"type":"wait_turn"}]'
start_case no-prompt '{}' 40 '[{"type":"sleep","seconds":1}]'
end_case unknown-step; refused "an unknown step" "unknown step type: dance"
end_case wait-first;   refused "a wait before any prompt" "wait_turn before any send"
end_case no-prompt;    refused "a run without a session" "Kiro wrote no session file"

# signal_when_running <name> <signal> sends it while a turn is running.
signal_when_running() {
  (( SKIPPING )) && return 0
  local t=0 pid
  pid="$(cat "$TMP/$1/driver.pid")"
  until compgen -G "$TMP/$1/kiro-home/sessions/*/*/messages.jsonl" >/dev/null; do
    if (( t >= 300 )) || ! kill -0 "$pid" 2>/dev/null; then fail "$1" "no turn was running to interrupt: $(cat "$TMP/$1/out")"; break; fi
    sleep 0.1; t=$((t + 1))
  done
  kill "-$2" "$pid"
}
section signals "interrupted while a turn runs"
start_case sigterm '{"turn":"never ends"}' 55 "$TURN"
start_case sigint '{"turn":"never ends"}' 55 "$TURN"
signal_when_running sigterm TERM
signal_when_running sigint INT
# The same signal at its worst moment: the app is forked, and the driver has not
# noted its pid yet. A copy of the driver sends it to itself there.
if (( ! SKIPPING )); then
  mkdir -p "$TMP/tree/agents/kiro-ide"
  ln -s "$ROOT/replaydata/_lib" "$TMP/tree/_lib"
  cp "$ROOT/replaydata/agents/kiro-ide/chat.mjs" "$TMP/tree/agents/kiro-ide/"
  awk '/^  APP_PID=\$!$/ { print "  echo \"$! $APP_DATA\" > \"$STAGING/forked\"; kill -TERM $$"; n++ } { print } END { exit n != 1 }' "$DRIVER" > "$TMP/tree/agents/kiro-ide/driver-interactive.sh" ||
    fail "TERM right after the fork" "the line that notes the pid was not found, so nothing was tested"
  chmod +x "$TMP/tree/agents/kiro-ide/driver-interactive.sh"
fi
CASE_DRIVER="$TMP/tree/agents/kiro-ide/driver-interactive.sh" start_case at-the-fork '{}' 40 "$TURN"
end_case at-the-fork
if (( ! SKIPPING )); then
  assert_eq "TERM right after the fork: exit reason" "nonzero(143)" "$REASON"
  # The app may have been ended before it wrote its pid down, so the pid the
  # driver forked is asked, not stand-in.pids.
  forked=""; data=""; read -r forked data < "$CASE/staging/forked" || true
  if [[ -z "$forked" || "$data" != /tmp/irr-kiro.* ]]; then
    fail "TERM right after the fork" "the driver noted no app, so nothing was tested"
  elif kill -0 "$forked" 2>/dev/null; then
    fail "TERM right after the fork: the app is gone" "pid $forked still runs"
    kill -9 "$forked"; rm -rf "$data"
  else
    pass "TERM right after the fork: the app is gone"
    if [[ -e "$data" ]]; then fail "TERM right after the fork: its directory is gone" "$data"; rm -rf "$data"; fi
  fi
fi
end_case sigterm; (( SKIPPING )) || assert_eq "TERM: exit reason" "nonzero(143)" "$REASON"; app_is_gone "TERM"
end_case sigint;  (( SKIPPING )) || assert_eq "INT: exit reason" "nonzero(130)" "$REASON"; app_is_gone "INT"

section quit "an app that does not quit by itself"
start_case stubborn '{"quit":"never"}' 40 "$TURN" KIRO_QUIT_WAIT_S=1
start_case leaves-helpers '{"quit":"main only"}' 40 "$TURN" KIRO_QUIT_WAIT_S=1
end_case stubborn; (( SKIPPING )) || assert_eq "it ignores TERM: the run is still good" ok "$REASON"; app_is_gone "it ignores TERM"
end_case leaves-helpers; app_is_gone "it leaves its helpers behind"

section foreign "the operator's own Kiro"
if (( ! SKIPPING )); then
  # On its own this section still needs a run to survive.
  [[ -z "$ONLY" ]] || run_case beside-foreign '{"quit":"main only"}' 40 "$TURN" KIRO_QUIT_WAIT_S=1
  alive=0
  while IFS= read -r p; do is_stand_in "$p" && alive=$((alive + 1)); done < "$TMP/foreign/home/stand-in.pids"
  assert_eq "it and both its helpers still run after every case" 3 "$alive"
fi

if (( SECTIONS_RUN == 0 )); then echo "kiro-ide-driver_test: no section named '$ONLY'"; exit 1; fi
if (( fails > 0 )); then echo "kiro-ide-driver_test: $fails FAILED"; exit 1; fi
echo "kiro-ide-driver_test: ALL PASS"
