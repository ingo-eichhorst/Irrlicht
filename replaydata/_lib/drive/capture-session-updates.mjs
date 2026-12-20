#!/usr/bin/env node
// capture-session-updates.mjs — record what a UI client of irrlichd receives
// (#2225). Usage:
//   capture-session-updates.mjs <ws-url> <output> <ready-file> [<owner-pid>]
//   capture-session-updates.mjs --preflight
//
// Each websocket frame becomes one line of <output>:
//   {"recv_ms":<Date.now() at receipt>,"frame":<the frame, byte for byte>}
// A frame that is not JSON is kept as {"recv_ms":…,"frame_text":"<text>"}, so
// every line still parses. JSON frames are spliced in verbatim rather than
// parsed and re-serialised, because JSON.stringify would round a number wider
// than a double. A raw CR or LF in valid JSON can only be whitespace between
// tokens (JSON.parse rejects one inside a string), so it becomes a space and
// the frame stays on its line. <ready-file> gets "open <ms>" once the socket
// is open.
//
// It needs node's global WebSocket, which Node ships unflagged from 22: without
// it, it exits 3 before doing anything, and --preflight asks only that.
//
// It stops on SIGTERM (exit 0), and on its own when the daemon closes the
// stream (exit 1) or when <owner-pid> is gone (exit 0): a capture outliving its
// run would otherwise keep a client attached to a daemon the run does not own
// (run-cell.sh --attach). Without <owner-pid> it watches process.ppid, which
// changes when the parent exits and the capture is reparented (checked on
// macOS: it reads 1 afterwards).
import { appendFileSync, writeFileSync } from "node:fs";

if (typeof WebSocket !== "function") {
  console.error(`capture-session-updates: node ${process.version} has no global WebSocket — Node 22 or later is required`);
  process.exit(3);
}
if (process.argv[2] === "--preflight") process.exit(0);

const [url, output, ready, ownerArg] = process.argv.slice(2);
if (!url || !output || !ready) process.exit(2);
const owner = Number(ownerArg) || 0;
const parent = process.ppid;
let stopping = false;
const ws = new WebSocket(url);
// irrlichd sends text frames (core/adapters/outbound/websocket/hub.go); a
// binary one is decoded rather than stored as "[object Blob]".
ws.binaryType = "arraybuffer";
const decoder = new TextDecoder();

function ownerGone() {
  if (!owner) return process.ppid !== parent;
  try {
    process.kill(owner, 0);
    return false;
  } catch (err) {
    return err.code === "ESRCH";
  }
}

function finish(code) {
  clearInterval(watchOwner);
  process.exit(code);
}

function stop() {
  if (stopping) return;
  stopping = true;
  ws.close();
  setTimeout(() => finish(0), 1000).unref();
}

const watchOwner = setInterval(() => {
  if (ownerGone()) stop();
}, 1000);

function stamp(data) {
  const recv = Date.now();
  const text = typeof data === "string" ? data : decoder.decode(data);
  try {
    JSON.parse(text);
    return `{"recv_ms":${recv},"frame":${text.replace(/[\r\n]/g, " ")}}`;
  } catch {
    return JSON.stringify({ recv_ms: recv, frame_text: text });
  }
}

let opened = false;
ws.addEventListener("open", () => {
  opened = true;
  writeFileSync(ready, `open ${Date.now()}\n`);
});
ws.addEventListener("message", (event) => appendFileSync(output, `${stamp(event.data)}\n`));
// The runner points at this script's stderr (ui-capture.log) when the capture
// fails, so the error says what it saw. node's WebSocket gives a refused
// connection no reason (on v26.7.0 event.error is a TypeError with an empty
// message), so the line says that rather than guess one. An error while
// stopping is our own: stop() closing a socket that is still connecting (the
// start's timeout) fires it too, and that is not something the daemon did.
ws.addEventListener("error", (event) => {
  if (stopping) {
    finish(0);
    return;
  }
  const detail = event.error?.message || event.message || "";
  console.error(
    `capture-session-updates: websocket error ${opened ? "after" : "before"} the stream opened on ${url}` +
      (detail ? `: ${detail}` : " (node gave no detail)"),
  );
  finish(1);
});
ws.addEventListener("close", () => finish(stopping ? 0 : 1));

process.on("SIGTERM", stop);
