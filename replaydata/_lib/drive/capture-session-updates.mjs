#!/usr/bin/env node
// capture-session-updates.mjs — record what a UI client of irrlichd receives
// (#2225). Usage: capture-session-updates.mjs <ws-url> <output> <ready-file>
//
// Each websocket frame becomes one line of <output>:
//   {"recv_ms":<Date.now() at receipt>,"frame":<the frame, byte for byte>}
// A frame that is not JSON is kept as {"recv_ms":…,"frame_text":"<text>"}, so
// every line still parses. JSON frames are spliced in verbatim rather than
// parsed and re-serialised, because JSON.stringify would round a number wider
// than a double. <ready-file> gets "open <ms>" once the socket is open.
//
// It stops on SIGTERM (exit 0), and on its own when the daemon closes the
// stream (exit 1) or when the process that started it is gone (exit 0): a
// capture outliving its run would otherwise keep a client attached to a
// daemon the run does not own (run-cell.sh --attach). "Gone" is read off
// process.ppid, which changes when the parent exits and the capture is
// reparented (checked on macOS: it reads 1 afterwards).
import { appendFileSync, writeFileSync } from "node:fs";

const [url, output, ready] = process.argv.slice(2);
if (!url || !output || !ready) process.exit(2);
const parent = process.ppid;
let stopping = false;
const ws = new WebSocket(url);
ws.binaryType = "arraybuffer";
const decoder = new TextDecoder();

function finish(code) {
  clearInterval(watchParent);
  process.exit(code);
}

function stop() {
  if (stopping) return;
  stopping = true;
  ws.close();
  setTimeout(() => finish(0), 1000).unref();
}

const watchParent = setInterval(() => {
  if (process.ppid !== parent) stop();
}, 1000);

function stamp(data) {
  const recv = Date.now();
  const text = typeof data === "string" ? data : decoder.decode(data);
  try {
    const parsed = JSON.parse(text);
    if (!/[\r\n]/.test(text)) return `{"recv_ms":${recv},"frame":${text}}`;
    return JSON.stringify({ recv_ms: recv, frame: parsed });
  } catch {
    return JSON.stringify({ recv_ms: recv, frame_text: text });
  }
}

ws.addEventListener("open", () => writeFileSync(ready, `open ${Date.now()}\n`));
ws.addEventListener("message", (event) => appendFileSync(output, `${stamp(event.data)}\n`));
ws.addEventListener("error", () => finish(1));
ws.addEventListener("close", () => finish(stopping ? 0 : 1));

process.on("SIGTERM", stop);
