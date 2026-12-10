import test from "node:test";
import assert from "node:assert/strict";
import {
  AuthRequired,
  SignedOut,
  TOKEN_KEY,
  createAdminApi,
  isSendableToken,
  storageTokenStore,
} from "./adminApi.mjs";

// memoryStore is a token store that keeps the token in a variable. Like
// fakeServer, it refuses more writes than a test needs, so a retry loop that
// never sends a request still ends.
function memoryStore(token = "") {
  let writes = 0;
  return {
    get: () => token,
    set: (value) => {
      if (++writes > 20) throw Error("the client stored a token too often");
      token = value;
    },
    clear: () => {
      token = "";
    },
  };
}

function jsonResponse(status, data) {
  return {
    status,
    ok: status >= 200 && status < 300,
    json: async () => data,
  };
}

// fakeServer answers like the management API: 401 unless the request carries
// "Bearer <token>", else whatever reply returns. It records every request,
// and refuses to answer more than a test needs, so a client that keeps
// retrying fails instead of looping forever.
function fakeServer(token, reply = () => jsonResponse(200, { ok: true })) {
  const requests = [];
  const fetch = async (url, init) => {
    if (requests.length >= 20) throw Error("the client sent too many requests");
    requests.push({ url, ...init });
    if (init.headers.Authorization !== "Bearer " + token)
      return jsonResponse(401, { error: "admin token required" });
    return reply(url, init);
  };
  return { fetch, requests };
}

// prompter answers the token prompts with answers, in order, and records why
// each prompt was shown. One prompt too many fails the request, so a retry
// that keeps failing cannot loop forever.
function prompter(...answers) {
  const reasons = [];
  const login = async (reason) => {
    reasons.push(reason);
    if (answers.length === 0) throw Error("asked for the admin token too often");
    return answers.shift();
  };
  return { login, reasons };
}

// tick lets pending promises and I/O callbacks run.
const tick = () => new Promise((resolve) => setImmediate(resolve));

test("sends the stored token as a bearer header and JSON bodies", async () => {
  const server = fakeServer("admin-secret-123456");
  const { api } = createAdminApi({
    fetch: server.fetch,
    store: memoryStore("admin-secret-123456"),
    login: prompter().login,
  });
  assert.deepEqual(await api("/tokens", "POST", { name: "ci" }), { ok: true });
  assert.deepEqual(server.requests, [
    {
      url: "/api/tokens",
      method: "POST",
      headers: {
        Authorization: "Bearer admin-secret-123456",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ name: "ci" }),
    },
  ]);
});

test("sends no authorization header and no body when there is none", async () => {
  const requests = [];
  const { api } = createAdminApi({
    fetch: async (url, init) => {
      requests.push({ url, ...init });
      return jsonResponse(200, {});
    },
    store: memoryStore(),
    login: prompter().login,
  });
  await api("/instances");
  assert.deepEqual(requests, [
    { url: "/api/instances", method: "GET", headers: {}, body: undefined },
  ]);
});

test("asks for the token on 401, keeps it and retries", async () => {
  const server = fakeServer("admin-secret-123456");
  const store = memoryStore();
  const { login, reasons } = prompter("  admin-secret-123456\n");
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  assert.deepEqual(await api("/settings"), { ok: true });
  assert.deepEqual(reasons, ["required"]);
  assert.equal(store.get(), "admin-secret-123456");
  assert.equal(server.requests.length, 2);
  // The token travels in the header only, never in the address.
  for (const request of server.requests)
    assert.equal(request.url, "/api/settings");
});

test("asks again after a wrong token, saying it was not accepted", async () => {
  const server = fakeServer("admin-secret-123456");
  const store = memoryStore("stale-token-0000000");
  const { login, reasons } = prompter(
    "wrong-token-0000000",
    "admin-secret-123456",
  );
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.deepEqual(reasons, ["invalid", "invalid"]);
  assert.equal(store.get(), "admin-secret-123456");
});

// A prompt left unanswered would hang the run; the timeout turns it into a
// failure.
test("concurrent requests share one prompt", { timeout: 5000 }, async () => {
  const server = fakeServer("admin-secret-123456");
  let prompts = 0;
  let answer;
  const { api } = createAdminApi({
    fetch: server.fetch,
    store: memoryStore(),
    login: () => {
      prompts++;
      return new Promise((resolve) => {
        answer = resolve;
      });
    },
  });
  const all = Promise.all([
    api("/instances"),
    api("/tokens"),
    api("/settings"),
  ]);
  while (!answer) await tick();
  // Let every first attempt reach its 401 before the token is entered.
  for (let i = 0; i < 10; i++) await tick();
  answer("admin-secret-123456");
  assert.equal((await all).length, 3);
  assert.equal(prompts, 1);
});

test("a 401 after another request changed the token retries without asking", async () => {
  const store = memoryStore("old-token-000000000");
  let calls = 0;
  const { api } = createAdminApi({
    fetch: async (url, init) => {
      calls++;
      if (calls === 1) {
        // While this request was in flight, a login elsewhere saved a new token.
        store.set("new-token-000000000");
        return jsonResponse(401, { error: "invalid admin token" });
      }
      assert.equal(init.headers.Authorization, "Bearer new-token-000000000");
      return jsonResponse(200, { ok: true });
    },
    store,
    login: prompter().login,
  });
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.equal(store.get(), "new-token-000000000");
});

test("cancelling the prompt fails with AuthRequired and forgets a bad token", async () => {
  const server = fakeServer("admin-secret-123456");
  const store = memoryStore("revoked-token-00000");
  const cancelled = prompter(null);
  const { api } = createAdminApi({
    fetch: server.fetch,
    store,
    login: cancelled.login,
  });
  await assert.rejects(api("/tokens"), (error) => {
    assert.ok(error instanceof AuthRequired, String(error));
    assert.match(error.message, /admin token/i);
    return true;
  });
  assert.deepEqual(cancelled.reasons, ["invalid"]);
  assert.equal(store.get(), "");

  // A blank entry counts as cancelling: no request is sent with it.
  const blank = prompter("   ");
  const sent = server.requests.length;
  const again = createAdminApi({
    fetch: server.fetch,
    store,
    login: blank.login,
  });
  await assert.rejects(again.api("/tokens"), AuthRequired);
  assert.deepEqual(blank.reasons, ["required"]);
  assert.equal(server.requests.length, sent + 1);
});

// Browsers refuse header values outside Latin-1, and the server only takes
// visible ASCII, so such a token is treated as refused without sending it.
test("a token the browser cannot send in a header is never sent", async () => {
  const server = fakeServer("admin-secret-123456");
  // A pasted token with a stray zero-width space.
  const store = memoryStore("admin-secret-123456\u200b");
  const { login, reasons } = prompter(
    "pässwörd-sehr-lang-12",
    "admin-secret-123456",
  );
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.deepEqual(reasons, ["invalid", "invalid"]);
  assert.equal(server.requests.length, 1);
  assert.equal(store.get(), "admin-secret-123456");
});

test("isSendableToken accepts visible ASCII only", () => {
  assert.equal(isSendableToken("sqladmin_0123456789abcdef!~"), true);
  for (const token of [
    "",
    "has space-123456789",
    "tab\tinside-123456789",
    "zero-width\u200b-123456789",
    "pässwörd-sehr-lang-12",
    "密码密码密码",
  ])
    assert.equal(isSendableToken(token), false, JSON.stringify(token));
});

// A request still in flight when the user signs out must not put its reply
// back on the screen.
test("signOut drops the replies to requests sent before it", async () => {
  const store = memoryStore("admin-secret-123456");
  const releases = [];
  const later = () => new Promise((resolve) => releases.push(resolve));
  const { api, signOut } = createAdminApi({
    fetch: async (url) => {
      if (url === "/api/slow-response") await later();
      return {
        status: 200,
        ok: true,
        json: async () => {
          if (url === "/api/slow-body") await later();
          return { objects: ["payroll"] };
        },
      };
    },
    store,
    login: prompter().login,
  });
  const pending = [api("/slow-response"), api("/slow-body")];
  while (releases.length < 2) await tick();
  signOut();
  assert.equal(store.get(), "");
  for (const release of releases) release();
  for (const reply of pending) await assert.rejects(reply, SignedOut);
});

// The connection test reads the raw response itself.
test("signOut also drops raw responses to requests sent before it", async () => {
  let release;
  const { request, signOut } = createAdminApi({
    fetch: async () => {
      await new Promise((resolve) => {
        release = resolve;
      });
      return jsonResponse(200, { ok: true });
    },
    store: memoryStore("admin-secret-123456"),
    login: prompter().login,
  });
  const pending = request("/connection/test", "POST", { dsn: "x" });
  while (!release) await tick();
  signOut();
  release();
  await assert.rejects(pending, SignedOut);
});

test("requests after signOut ask for the token again", async () => {
  const server = fakeServer("admin-secret-123456");
  const store = memoryStore("admin-secret-123456");
  const { login, reasons } = prompter("admin-secret-123456");
  const { api, signOut } = createAdminApi({ fetch: server.fetch, store, login });
  await api("/tokens");
  signOut();
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.deepEqual(reasons, ["required"]);
});

test("request returns the raw response for callers that read it themselves", async () => {
  const server = fakeServer("admin-secret-123456", () =>
    jsonResponse(400, { ok: false, error: "connection refused" }),
  );
  const { request } = createAdminApi({
    fetch: server.fetch,
    store: memoryStore("admin-secret-123456"),
    login: prompter().login,
  });
  const response = await request("/connection/test", "POST", { dsn: "x" });
  assert.equal(response.status, 400);
  assert.deepEqual(await response.json(), {
    ok: false,
    error: "connection refused",
  });
});

test("api reports API errors and empty replies", async () => {
  const replies = [
    { status: 204, ok: true, json: async () => assert.fail("204 has no body") },
    jsonResponse(409, { error: "instance exists" }),
    {
      status: 502,
      ok: false,
      json: async () => {
        throw new SyntaxError("Unexpected token <");
      },
    },
  ];
  const { api } = createAdminApi({
    fetch: async () => replies.shift(),
    store: memoryStore(),
    login: prompter().login,
  });
  assert.deepEqual(await api("/instances/x", "DELETE"), {});
  await assert.rejects(api("/instances", "POST", {}), /instance exists/);
  await assert.rejects(api("/instances"), /Request failed \(502\)/);
});

test("storageTokenStore keeps the token under one key", () => {
  const items = new Map();
  const storage = {
    getItem: (key) => (items.has(key) ? items.get(key) : null),
    setItem: (key, value) => items.set(key, String(value)),
    removeItem: (key) => items.delete(key),
  };
  const store = storageTokenStore(storage);
  assert.equal(store.get(), "");
  store.set("admin-secret-123456");
  assert.equal(items.get(TOKEN_KEY), "admin-secret-123456");
  assert.equal(store.get(), "admin-secret-123456");
  store.clear();
  assert.equal(items.has(TOKEN_KEY), false);

  // Storage that is full or read-only refuses the write; the token entered
  // is kept in memory instead of a stale stored one.
  const full = new Map([[TOKEN_KEY, "stale-token-0000000"]]);
  const refusing = storageTokenStore({
    getItem: (key) => (full.has(key) ? full.get(key) : null),
    setItem: () => {
      throw new Error("QuotaExceededError");
    },
    removeItem: (key) => full.delete(key),
  });
  refusing.set("admin-secret-123456");
  assert.equal(refusing.get(), "admin-secret-123456");
  refusing.clear();
  assert.equal(refusing.get(), "");

  // Without usable storage (blocked site data, or none at all) the token
  // lasts until the page is closed.
  const denied = () => {
    throw new Error("denied");
  };
  for (const unusable of [
    { getItem: denied, setItem: denied, removeItem: denied },
    undefined,
  ]) {
    const fallback = storageTokenStore(unusable);
    assert.equal(fallback.get(), "");
    fallback.set("admin-secret-123456");
    assert.equal(fallback.get(), "admin-secret-123456");
    fallback.clear();
    assert.equal(fallback.get(), "");
  }
});
