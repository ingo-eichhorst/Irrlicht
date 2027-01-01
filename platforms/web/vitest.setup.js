// Minimum DOM required for irrlicht.js top-level wiring. Exported so the
// snapshots/ render test re-applies the same scaffold per scene instead of
// keeping a divergent copy that silently goes stale (issue #757).
export const SETUP_BODY = `
  <header></header>
  <button id="theme-toggle"></button>
  <button id="view-mode-cycle">Context</button>
  <button id="summary-collapse-all"></button>
  <button id="settings-toggle"></button>
  <button id="settings-close"></button>
  <dialog id="settings-backdrop"></dialog>
  <div id="settings-providers"></div>
  <div id="session-list"></div>
  <div id="app-version"></div>
  <div id="empty-state"></div>
  <div id="ws-dot" class="ws-dot"></div>
  <span id="ws-label"></span>
  <div id="quota-chips"></div>
  <div id="app-state-icons"></div>
  <div id="gt-container" style="display:none"></div>
  <div id="connection-banner"></div>
  <div id="settings-perm-note"></div>
  <div id="elfdans-section" hidden></div>
  <button id="settings-review-permissions"></button>
  <dialog id="permissions-backdrop">
    <h2 id="permissions-title"></h2>
    <p id="permissions-intro"></p>
    <div id="permissions-body"></div>
    <button id="permissions-apply"></button>
  </dialog>
`;
document.body.innerHTML = SETUP_BODY;

// A browser stops a page's timers when the page goes away. Here the timers are
// Node's, and they outlive the jsdom page: vitest removes `document` at the end
// of a test file, and irrlicht.js's 1 s tick could still fire before the worker
// exited. That threw "document is not defined" and failed a run in which every
// test had passed. So a callback does not run once the page is gone.
// pageTimers.test.js covers this.
for (const name of ['setTimeout', 'setInterval']) {
  const start = globalThis[name];
  globalThis[name] = (callback, ms, ...args) => start(() => {
    if (typeof document !== 'undefined') callback(...args);
  }, ms);
}

// Recent Node versions ship an experimental Web Storage global whose
// `localStorage` getter returns undefined (with a warning) unless
// --localstorage-file is passed — and because that key already exists on
// globalThis, vitest's jsdom global merge leaves it shadowing jsdom's
// working implementation, so every bare `localStorage` access in app and
// test code sees undefined. Pin a plain in-memory Web Storage implementation
// so the suite behaves identically on every Node version (fresh per test
// file, exactly like jsdom's own per-environment storage).
function memoryStorage() {
  const map = new Map();
  return {
    get length() { return map.size; },
    key(i) { return [...map.keys()][i] ?? null; },
    getItem(k) { return map.has(String(k)) ? map.get(String(k)) : null; },
    setItem(k, v) { map.set(String(k), String(v)); },
    removeItem(k) { map.delete(String(k)); },
    clear() { map.clear(); },
  };
}
Object.defineProperty(globalThis, 'localStorage', {
  configurable: true,
  value: memoryStorage(),
});

// jsdom has no canvas — give paintRowHistory the minimal 2D context it uses
// so tests that render session rows don't trip an unhandled rejection.
HTMLCanvasElement.prototype.getContext = () => ({
  setTransform: () => {},
  clearRect: () => {},
  fillRect: () => {},
});

// Pin matchMedia to a stub that matches no query, so the suite does not depend
// on the jsdom version. jsdom 31.0.1 has no window.matchMedia; jsdom 31.3.0
// ships one that answers (prefers-color-scheme: light) as true, which turns
// resolvedTheme()'s no-preference fallback from dark to light.
window.matchMedia = (query) => ({
  matches: false,
  media: query,
  addEventListener: () => {},
  removeEventListener: () => {},
  addListener: () => {},
  removeListener: () => {},
});

// Stub WebSocket — supports ws.onopen/onmessage/onerror/onclose assignments
// (irrlicht.js uses property assignment, not addEventListener). Tests can
// call lastMockWebSocket.simulateOpen() / simulateMessage(data) to exercise
// the connect() and reconnect paths.
class MockWebSocket {
  onopen = null;
  onmessage = null;
  onerror = null;
  onclose = null;
  readyState = 0; // CONNECTING
  constructor(url) {
    this.url = url;
    global.lastMockWebSocket = this;
  }
  addEventListener() { /* unused: tests dispatch via onopen/onmessage/onerror/onclose property assignment instead */ }
  send() { /* unused: no test currently asserts on outgoing frames */ }
  close() {
    this.readyState = 3; // CLOSED
    if (this.onclose) this.onclose({ code: 1000, reason: '' });
  }
  simulateOpen() {
    this.readyState = 1; // OPEN
    if (this.onopen) this.onopen({});
  }
  simulateMessage(data) {
    const payload = typeof data === 'string' ? data : JSON.stringify(data);
    if (this.onmessage) this.onmessage({ data: payload });
  }
}
global.WebSocket = MockWebSocket;

// waitForNewSocket resolves with the socket the dashboard opened after
// `closed` (its reconnect timer fires 1 s after a close), polling rather than
// faking timers — fake timers deadlock on irrlicht.js's own setInterval
// loops. Fails with the elapsed time when none appears within `ms`.
global.waitForNewSocket = async (closed, ms = 3000) => {
  const start = Date.now();
  while (global.lastMockWebSocket === closed) {
    if (Date.now() - start > ms) throw new Error(`no reconnect within ${Date.now() - start} ms`);
    await new Promise((r) => setTimeout(r, 50));
  }
  return global.lastMockWebSocket;
};

// Stub fetch — all call sites have .catch(() => null)
global.fetch = () => Promise.reject(new Error('no server'));

// Stub Notification
global.Notification = class {
  static permission = 'default';
  static requestPermission() { return Promise.resolve('default'); }
};
