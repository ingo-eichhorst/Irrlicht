// chat.mjs — the kiro-ide driver's hands on Kiro's chat panel, over the
// DevTools protocol (#2192). Node's own fetch and WebSocket, no dependency.
//
//   node chat.mjs state <port>          one word: no-chat | no-model-menu | ready
//   node chat.mjs pick-model <port>     choose the cheapest model; prints
//                                       <name><TAB><credit factor>
//   node chat.mjs send <port>           type stdin into the chat and press Enter
//
// It reads the page only to act on it. What a recording says happened comes
// from the session store on disk, never from here.
//
// Every call makes ONE attempt and gives up after CALL_LIMIT_MS; the driver
// owns the waiting, so a signal to the driver is never stuck behind this file.
// Exit 0 done, 3 refused (the page is there and says no), 1 could not look.
//
// WHERE THE CHAT IS (Kiro IDE 1.7.76, measured 2026-12-27). The panel is a
// webview: a target of type `iframe` with a vscode-webview:// URL. It has two
// execution contexts, and the editor is in the inner one, so each is asked.
// Signed out, the editor is there all the same and only the model menu is
// missing — so `no-model-menu` is what "nobody is signed in" looks like, and an
// editor alone proves nothing about the account.

const CALL_LIMIT_MS = 10_000;
const EDITOR = ".ProseMirror";
const MENU_BUTTON = "button.model-selector-trigger";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

class Refusal extends Error {}

const [command, port] = process.argv.slice(2);
if (!["state", "pick-model", "send"].includes(command) || !/^[0-9]+$/.test(port ?? "")) {
  console.error("usage: node chat.mjs state|pick-model|send <port>");
  process.exit(2);
}
if (typeof WebSocket !== "function") {
  console.error(`chat.mjs needs a Node with its own WebSocket (22 or later), this is ${process.version}`);
  process.exit(1);
}
setTimeout(() => {
  console.error(`chat.mjs ${command}: no answer within ${CALL_LIMIT_MS / 1000}s`);
  process.exit(1);
}, CALL_LIMIT_MS).unref();

// openChat connects to the webview that holds the chat editor, or returns null
// when no webview has one yet.
async function openChat() {
  const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  for (const t of targets) {
    if (t.type !== "iframe" || !String(t.url).startsWith("vscode-webview://")) continue;
    const chat = await connect(t.webSocketDebuggerUrl);
    if (chat) return chat;
  }
  return null;
}

async function connect(url) {
  const ws = new WebSocket(url);
  await new Promise((resolve, reject) => {
    ws.onopen = resolve;
    ws.onerror = () => reject(new Error("the webview's DevTools socket refused the connection"));
  });
  let lastId = 0;
  const waiting = new Map();
  const contexts = new Set();
  ws.onmessage = (m) => {
    const d = JSON.parse(m.data);
    if (d.id) {
      waiting.get(d.id)?.(d);
      waiting.delete(d.id);
    } else if (d.method === "Runtime.executionContextCreated") {
      contexts.add(d.params.context.id);
    }
  };
  const call = (method, params = {}) =>
    new Promise((resolve) => {
      const id = ++lastId;
      waiting.set(id, resolve);
      ws.send(JSON.stringify({ id, method, params }));
    });
  const evaluate = async (expression, contextId) => {
    const r = await call("Runtime.evaluate", { expression, contextId, returnByValue: true });
    return r.result?.result?.value;
  };
  // Runtime.enable reports every context that exists before it answers.
  await call("Runtime.enable");
  for (const id of contexts) {
    if (await evaluate(`!!document.querySelector(${JSON.stringify(EDITOR)})`, id)) {
      return { call, page: (expression) => evaluate(expression, id) };
    }
  }
  ws.close();
  return null;
}

async function until(limitMs, probe) {
  const end = Date.now() + limitMs;
  for (;;) {
    const v = await probe();
    if (v || Date.now() >= end) return v;
    await sleep(100);
  }
}

const buttonText = `(document.querySelector(${JSON.stringify(MENU_BUTTON)})?.innerText ?? "").trim()`;

async function pickModel(chat) {
  const readMenu = () =>
    chat.page(`[...document.querySelectorAll("[role=option]")].map((o) => ({
      id: o.id,
      name: (o.querySelector(".chat-input-popup-option-name")?.innerText ?? "").trim(),
      rate: (o.querySelector(".kiro-model-panel-option-rate")?.innerText ?? "").trim(),
    }))`);
  await chat.page(`document.querySelector(${JSON.stringify(MENU_BUTTON)})?.click()`);
  const menu = (await until(3000, async () => {
    const m = await readMenu();
    return m?.length ? m : null;
  })) ?? [];
  // Only an entry whose price can be read is a candidate: an unread price is
  // not a low one.
  const priced = menu.flatMap((m) => {
    const factor = /^([0-9]+(?:\.[0-9]+)?)x credits?$/i.exec(m.rate)?.[1];
    return m.id && m.name && factor !== undefined ? [{ ...m, factor: Number(factor) }] : [];
  });
  if (priced.length === 0) {
    throw new Refusal(`no model can be chosen: the model menu has ${menu.length} entries and none with a readable credit factor`);
  }
  const cheapest = priced.reduce((a, b) => (b.factor < a.factor ? b : a));
  await chat.page(`document.getElementById(${JSON.stringify(cheapest.id)})?.click()`);
  const chosen = await until(3000, async () => (await chat.page(buttonText)) === cheapest.name);
  if (!chosen) {
    throw new Refusal(`no model can be chosen: "${cheapest.name}" was clicked, and the menu button still says "${await chat.page(buttonText)}"`);
  }
  return `${cheapest.name}\t${cheapest.factor}`;
}

async function send(chat, text) {
  const editorText = () => chat.page(`document.querySelector(${JSON.stringify(EDITOR)}).innerText.trim()`);
  await chat.page(`document.querySelector(${JSON.stringify(EDITOR)}).focus()`);
  await chat.call("Input.insertText", { text });
  if (!(await until(2000, async () => (await editorText()) === text))) {
    throw new Refusal("the prompt did not arrive in the chat editor as it was typed");
  }
  const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
  await chat.call("Input.dispatchKeyEvent", { type: "keyDown", text: "\r", ...enter });
  await chat.call("Input.dispatchKeyEvent", { type: "keyUp", ...enter });
  if (!(await until(3000, async () => (await editorText()) !== text))) {
    throw new Refusal("Enter did not send the prompt: it is still in the chat editor");
  }
}

async function main() {
  const chat = await openChat();
  if (command === "state") {
    if (!chat) return "no-chat";
    return (await chat.page(buttonText)) ? "ready" : "no-model-menu";
  }
  if (!chat) throw new Refusal("the chat editor was not found");
  if (command === "pick-model") return pickModel(chat);
  let text = "";
  for await (const chunk of process.stdin.setEncoding("utf8")) text += chunk;
  await send(chat, text);
  return "";
}

try {
  const answer = await main();
  if (answer) console.log(answer);
  process.exit(0);
} catch (err) {
  console.error(`chat.mjs ${command}: ${err.message}`);
  process.exit(err instanceof Refusal ? 3 : 1);
}
