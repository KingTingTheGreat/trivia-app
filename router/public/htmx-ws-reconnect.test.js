// Tests for the reconnect behaviour of the htmx ws extension (htmx-ws.js), which the
// buzzer page relies on. The extension is loaded with a fake htmx, DOM and WebSocket.
// Run with: node --test router/public/
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const SOURCE = fs.readFileSync(path.join(__dirname, "htmx-ws.js"), "utf8");
const URL = "ws://localhost:8080/buzz";

class FakeSocket {
  constructor(url) {
    this.url = url;
    this.OPEN = 1;
    this.readyState = 0;
    this.closed = false;
    this.sent = [];
    this.listeners = {};
  }
  addEventListener(name, handler) {
    (this.listeners[name] ||= []).push(handler);
  }
  send(msg) {
    this.sent.push(msg);
  }
  close() {
    this.closed = true;
  }
  // test helpers: what the browser does
  fireOpen() {
    this.readyState = 1;
    this.onopen({ type: "open" });
  }
  fireClose(code) {
    this.readyState = 3;
    this.onclose({ type: "close", code });
  }
}

function load({ random = 0.5, reconnectDelay } = {}) {
  const timers = [];
  const sockets = [];
  const events = [];
  const state = { inBody: true };
  const elt = { attrs: { "ws-connect": URL }, data: {} };

  const htmx = {
    config: {},
    defineExtension(name, ext) {
      this.ext = ext;
    },
    createWebSocket(url) {
      const s = new FakeSocket(url);
      sockets.push(s);
      return s;
    },
  };
  if (reconnectDelay) htmx.config.wsReconnectDelay = reconnectDelay;

  const api = {
    bodyContains: () => state.inBody,
    getAttributeValue: (e, name) => e.attrs[name],
    hasAttribute: (e, name) => name in e.attrs,
    getInternalData: (e) => e.data,
    triggerEvent(e, name, detail) {
      events.push({ name, detail });
      return true;
    },
    triggerErrorEvent(e, name, detail) {
      events.push({ name, detail });
    },
  };

  const context = vm.createContext({
    htmx,
    console: { log() {} },
    Math: Object.assign(Object.create(Math), { random: () => random }),
    setTimeout(fn, ms) {
      timers.push({ fn, ms });
      return timers.length;
    },
  });
  vm.runInContext(SOURCE, context, { filename: "htmx-ws.js" });

  htmx.ext.init(api);
  elt.querySelectorAll = () => [];
  htmx.ext.onEvent("htmx:beforeProcessNode", { target: elt, detail: { elt } });

  return {
    htmx,
    sockets,
    timers,
    events,
    state,
    elt,
    closeEvents: () => events.filter((e) => e.name === "htmx:wsClose"),
    runTimers() {
      while (timers.length) timers.shift().fn();
    },
  };
}

test("connects to the ws-connect url", () => {
  const w = load();
  assert.equal(w.sockets.length, 1);
  assert.equal(w.sockets[0].url, URL);
});

test("defaults to full-jitter reconnect delay", () => {
  const w = load();
  assert.equal(w.htmx.config.wsReconnectDelay, "full-jitter");
});

for (const code of [1006, 1012, 1013]) {
  test(`reconnects after close ${code}`, () => {
    const w = load();
    w.sockets[0].fireOpen();
    w.sockets[0].fireClose(code);
    assert.equal(w.timers.length, 1, "a reconnect timer is scheduled");
    assert.equal(w.sockets.length, 1, "not before the delay");
    w.runTimers();
    assert.equal(w.sockets.length, 2, "a new socket is created");
    assert.equal(w.sockets[1].url, URL);
    assert.equal(w.closeEvents().length, 1);
    assert.equal(w.closeEvents()[0].detail.event.code, code);
  });
}

for (const code of [1000, 1001, 1002, 1008, 1011, 4000, undefined]) {
  test(`does not reconnect after close ${code}`, () => {
    const w = load();
    w.sockets[0].fireOpen();
    w.sockets[0].fireClose(code);
    assert.equal(w.timers.length, 0);
    w.runTimers();
    assert.equal(w.sockets.length, 1);
    // page code still gets told about the close
    assert.equal(w.closeEvents().length, 1);
  });
}

test("does not reconnect when the element left the page", () => {
  const w = load();
  w.sockets[0].fireOpen();
  w.state.inBody = false;
  w.sockets[0].fireClose(1006);
  assert.equal(w.timers.length, 0);
  assert.equal(w.sockets.length, 1);
  assert.equal(w.sockets[0].closed, true, "socket is closed for good");
});

test("full-jitter backoff grows with consecutive failures and caps at 2^6 seconds", () => {
  const w = load({ random: 0.5 });
  const delays = [];
  for (let i = 0; i < 9; i++) {
    w.sockets[w.sockets.length - 1].fireClose(1006); // never opened
    delays.push(w.timers[w.timers.length - 1].ms);
    w.runTimers();
  }
  // maxDelay = 1000 * 2^min(retry, 6); random() = 0.5
  assert.deepEqual(delays, [500, 1000, 2000, 4000, 8000, 16000, 32000, 32000, 32000]);
});

test("a successful open resets the backoff", () => {
  const w = load({ random: 1 });
  for (let i = 0; i < 3; i++) {
    w.sockets.at(-1).fireClose(1006);
    w.runTimers();
  }
  w.sockets.at(-1).fireOpen();
  w.sockets.at(-1).fireClose(1006);
  assert.equal(w.timers.at(-1).ms, 1000, "back to the first-retry delay");
});

test("honours a custom reconnect delay function", () => {
  const seen = [];
  const w = load({
    reconnectDelay: (n) => {
      seen.push(n);
      return 123;
    },
  });
  w.sockets[0].fireClose(1006);
  assert.equal(w.timers[0].ms, 123);
  w.runTimers();
  w.sockets[1].fireClose(1006);
  assert.deepEqual(seen, [0, 1]);
});

test("queues sends until the socket is open", () => {
  const w = load();
  const wrapper = w.elt.data.webSocket;
  wrapper.send("hello");
  assert.deepEqual(w.sockets[0].sent, []);
  w.sockets[0].fireOpen();
  assert.deepEqual(w.sockets[0].sent, ["hello"]);
});
