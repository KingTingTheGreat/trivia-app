// Tests for play-ws.js (the buzzer page's websocket close/open handling).
// Run with: node --test router/public/
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const SOURCE = fs.readFileSync(path.join(__dirname, "play-ws.js"), "utf8");
const LOADING = "<svg>spinner</svg>";

// flushes promise callbacks (microtasks) queued by the script
const flush = () => new Promise((resolve) => setImmediate(resolve));

// loads play-ws.js into a fresh context with fake browser globals
function load({ pathname = "/play/bob", href = "http://localhost:8080/play/bob" } = {}) {
  const listeners = {};
  const timers = [];
  const redirects = [];
  const sent = [];
  const logs = [];
  const playerData = { innerHTML: "" };

  const location = {
    pathname,
    get href() {
      return href;
    },
    set href(value) {
      redirects.push(value);
    },
  };

  const context = vm.createContext({
    window: { location },
    document: {
      addEventListener(name, handler) {
        (listeners[name] ||= []).push(handler);
      },
      getElementById(id) {
        assert.equal(id, "player-data", "script touched an unexpected element");
        return playerData;
      },
    },
    loading: LOADING,
    console: { log: (...args) => logs.push(args) },
    // timers are recorded and run on demand so tests don't wait
    setTimeout(fn, ms) {
      timers.push({ fn, ms });
      return timers.length;
    },
  });
  vm.runInContext(SOURCE, context, { filename: "play-ws.js" });

  return {
    listeners,
    timers,
    redirects,
    sent,
    logs,
    playerData,
    dispatch(name, detail = {}) {
      for (const handler of listeners[name] || []) {
        handler({ detail });
      }
    },
    close(code) {
      this.dispatch("htmx:wsClose", { event: { code } });
    },
    open() {
      const socket = { send: (msg) => sent.push(msg) };
      this.dispatch("htmx:wsOpen", { event: { currentTarget: socket } });
    },
    // runs recorded timers (what setTimeout would eventually do) and flushes promises
    async runTimers() {
      while (timers.length) {
        timers.shift().fn();
      }
      await flush();
    },
  };
}

const spinner = `<div class="m-8">${LOADING}</div>`;

test("the script parses", () => {
  new vm.Script(SOURCE, { filename: "play-ws.js" });
});

test("is inert outside /play pages", () => {
  for (const pathname of ["/", "/admin", "/leaderboard", "/game", "/pla"]) {
    const page = load({ pathname });
    assert.deepEqual(Object.keys(page.listeners), [], `registered listeners on ${pathname}`);
  }
});

test("registers its listeners on /play pages", () => {
  for (const pathname of ["/play/bob", "/play/", "/playground"]) {
    const page = load({ pathname });
    assert.deepEqual(Object.keys(page.listeners).sort(), [
      "htmx:wsAfterMessage",
      "htmx:wsBeforeMessage",
      "htmx:wsClose",
      "htmx:wsOpen",
    ]);
  }
});

test("wsOpen sends the verification message with the current URL", () => {
  const href = "http://192.168.1.5:8080/play/bob%20smith";
  const page = load({ href });
  page.open();
  assert.equal(page.sent.length, 1);
  assert.deepEqual(JSON.parse(page.sent[0]), {
    name: "",
    HEADERS: { "HX-Current-URL": href },
  });
});

test("wsOpen sends verification again on every (re)connect", () => {
  const page = load();
  page.open();
  page.close(1006);
  page.open();
  assert.equal(page.sent.length, 2);
  assert.equal(page.sent[0], page.sent[1]);
});

for (const code of [1006, 1012, 1013]) {
  test(`close ${code} shows the spinner and lets htmx reconnect`, async () => {
    const page = load();
    page.close(code);
    assert.equal(page.playerData.innerHTML, spinner);
    assert.equal(page.timers.length, 0, "no redirect timer should be scheduled");
    await page.runTimers();
    assert.deepEqual(page.redirects, []);
  });
}

test("gives up after 5 consecutive reconnectable closes", async () => {
  const page = load();
  for (let i = 1; i <= 5; i++) {
    page.close(1006);
    await page.runTimers();
    assert.deepEqual(page.redirects, [], `redirected after close #${i}`);
  }
  // the 6th close in a row sends the player home
  page.close(1006);
  assert.equal(page.playerData.innerHTML, spinner);
  assert.equal(page.timers.length, 1, "redirect timer scheduled");
  assert.equal(page.timers[0].ms, 500);
  assert.deepEqual(page.redirects, [], "redirect waits for the timer");
  await page.runTimers();
  assert.deepEqual(page.redirects, ["/"]);
});

test("a successful open resets the failure counter", async () => {
  const page = load();
  for (let round = 0; round < 3; round++) {
    for (let i = 0; i < 5; i++) {
      page.close(1006);
    }
    page.open(); // reconnected: counter resets
  }
  await page.runTimers();
  assert.deepEqual(page.redirects, [], "never failed 6 times in a row");

  for (let i = 0; i < 5; i++) {
    page.close(1006);
  }
  await page.runTimers();
  assert.deepEqual(page.redirects, []);
  page.close(1012);
  await page.runTimers();
  assert.deepEqual(page.redirects, ["/"]);
});

test("different reconnectable codes share one failure counter", async () => {
  const page = load();
  for (const code of [1006, 1012, 1013, 1006, 1012]) {
    page.close(code);
  }
  await page.runTimers();
  assert.deepEqual(page.redirects, []);
  page.close(1013);
  await page.runTimers();
  assert.deepEqual(page.redirects, ["/"]);
});

for (const [code, why] of [
  [1000, "normal closure (e.g. player removed, game reset)"],
  [1001, "going away"],
  [1008, "policy violation"],
  [1011, "server error"],
  [4000, "replaced by a newer connection"],
  [undefined, "no code"],
]) {
  test(`close ${code} (${why}) goes home after 500ms`, async () => {
    const page = load();
    page.close(code);
    assert.equal(page.playerData.innerHTML, spinner);
    assert.equal(page.timers.length, 1);
    assert.equal(page.timers[0].ms, 500);
    assert.deepEqual(page.redirects, [], "must not redirect before the timer fires");
    await page.runTimers();
    assert.deepEqual(page.redirects, ["/"]);
  });
}

test("a final close still redirects even after earlier reconnects", async () => {
  const page = load();
  page.close(1006);
  page.open();
  page.close(4000);
  await page.runTimers();
  assert.deepEqual(page.redirects, ["/"]);
});

test("message hooks don't throw", () => {
  const page = load();
  page.dispatch("htmx:wsBeforeMessage");
  page.dispatch("htmx:wsAfterMessage", { message: "<div></div>" });
  assert.ok(page.logs.length >= 2);
});
