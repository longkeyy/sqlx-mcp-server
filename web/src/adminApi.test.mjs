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

function jsonResponse(status, data, headers = {}) {
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: (name) => headers[name] ?? null },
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

// prompter answers the sign-in prompts with answers, in order, and records why
// each prompt was shown. One prompt too many fails the request, so a retry
// that keeps failing cannot loop forever. An answer is the session the sign-in
// obtained, or nothing when the user gave up.
function prompter(...answers) {
  const reasons = [];
  const login = async (reason) => {
    reasons.push(reason);
    if (answers.length === 0) throw Error("asked to sign in too often");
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

test("asks to sign in on 401, keeps the session it is given and retries", async () => {
  const server = fakeServer("sqlsess_valid");
  const store = memoryStore();
  const { login, reasons } = prompter("sqlsess_valid");
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  assert.deepEqual(await api("/settings"), { ok: true });
  assert.deepEqual(reasons, ["required"]);
  assert.equal(store.get(), "sqlsess_valid");
  assert.equal(server.requests.length, 2);
  // The session travels in the header only, never in the address.
  for (const request of server.requests)
    assert.equal(request.url, "/api/settings");
});

test("a session that has ended is asked about again, and says so", async () => {
  const server = fakeServer("sqlsess_valid");
  const store = memoryStore("sqlsess_ended");
  const { login, reasons } = prompter("sqlsess_valid");
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.deepEqual(reasons, ["invalid"]);
  assert.equal(store.get(), "sqlsess_valid");
});

// A session that is refused right after it was issued is a problem of the
// server (it restarted, the password changed again), which signing in once
// more in the same breath would not mend. The sign-in is not asked for again;
// the next request asks.
test("a session refused at once is reported, not asked for again", async () => {
  const server = fakeServer("sqlsess_valid");
  const store = memoryStore("sqlsess_ended");
  const { login, reasons } = prompter("sqlsess_refused", "sqlsess_valid");
  const { api } = createAdminApi({ fetch: server.fetch, store, login });
  await assert.rejects(api("/tokens"), /admin token required/);
  assert.deepEqual(reasons, ["invalid"]);
  assert.equal(server.requests.length, 2);
  // The next call asks again, and nothing is stuck.
  assert.deepEqual(await api("/tokens"), { ok: true });
  assert.deepEqual(reasons, ["invalid", "invalid"]);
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

// The first of them to be refused forgets the session, so the others find none
// by the time theirs is refused; they join the prompt that is open.
test("requests sent with a session that ended share one prompt", { timeout: 5000 }, async () => {
  const server = fakeServer("sqlsess_valid");
  const store = memoryStore("sqlsess_ended");
  let prompts = 0;
  let answer;
  const { api } = createAdminApi({
    fetch: server.fetch,
    store,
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
  for (let i = 0; i < 10; i++) await tick();
  answer("sqlsess_valid");
  assert.equal((await all).length, 3);
  assert.equal(prompts, 1);
});

test("requests waiting for one sign-in are not asked again when its session is refused", { timeout: 5000 }, async () => {
  const server = fakeServer("sqlsess_valid");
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
  const all = Promise.allSettled([api("/instances"), api("/tokens"), api("/settings")]);
  while (!answer) await tick();
  for (let i = 0; i < 10; i++) await tick();
  answer("sqlsess_refused");
  const settled = await all;
  assert.deepEqual(
    settled.map((s) => s.status),
    ["rejected", "rejected", "rejected"],
  );
  for (const s of settled) assert.match(s.reason.message, /admin token required/);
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

// The sign-in another request made is not this request's to ask for again: if
// the session it gave is refused as well, that is a fault to report.
test("a session replaced while a request was in flight, and refused too, is reported and not asked for again", async () => {
  const store = memoryStore("old-token-000000000");
  const sent = [];
  const prompts = prompter();
  const { api } = createAdminApi({
    fetch: async (url, init) => {
      sent.push(init.headers.Authorization);
      // A sign-in elsewhere saved a new session while the first request was
      // in flight.
      if (sent.length === 1) store.set("new-token-000000000");
      return jsonResponse(401, { error: "admin token required" });
    },
    store,
    login: prompts.login,
  });
  await assert.rejects(api("/tokens"), /admin token required/);
  assert.deepEqual(sent, [
    "Bearer old-token-000000000",
    "Bearer new-token-000000000",
  ]);
  assert.deepEqual(prompts.reasons, []);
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
    assert.match(error.message, /sign in/i);
    return true;
  });
  assert.deepEqual(cancelled.reasons, ["invalid"]);
  assert.equal(store.get(), "");

  // Nothing at all counts as cancelling too: no request is sent with it.
  const blank = prompter("");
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
    "p\u00e4ssw\u00f6rd-sehr-lang-12",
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
    "p\u00e4ssw\u00f6rd-sehr-lang-12",
    "\u5bc6\u7801\u5bc6\u7801\u5bc6\u7801",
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
    fetch: async (url) => {
      if (url === "/api/admin/logout") return jsonResponse(204, undefined);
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

// The server forgets a session when told to. Whether the message arrives or
// not, the browser has forgotten it, so the answer is of no interest, and
// least of all a reason to ask for a sign-in in order to sign out.
test("signOut ends the session at the server with a request of its own", async () => {
  const calls = [];
  const store = memoryStore("sqlsess_mine");
  const { signOut } = createAdminApi({
    fetch: async (url, init) => {
      calls.push({ url, ...init });
      return jsonResponse(401, { error: "invalid admin token" });
    },
    store,
    login: prompter().login,
  });
  signOut();
  await tick();
  assert.deepEqual(calls, [
    {
      url: "/api/admin/logout",
      method: "POST",
      headers: { Authorization: "Bearer sqlsess_mine" },
    },
  ]);
  assert.equal(store.get(), "");
});

test("a sign-out the server never hears of is still a sign-out", async () => {
  const store = memoryStore("sqlsess_mine");
  const { signOut } = createAdminApi({
    fetch: async () => {
      throw new TypeError("Failed to fetch");
    },
    store,
    login: prompter().login,
  });
  signOut();
  // An unhandled rejection would fail the run.
  for (let i = 0; i < 5; i++) await tick();
  assert.equal(store.get(), "");
});

test("a sign-out whose request cannot even be started is still a sign-out", () => {
  const store = memoryStore("sqlsess_mine");
  const { signOut } = createAdminApi({
    // Not an async function: it throws before it returns anything.
    fetch: () => {
      throw new TypeError("fetch is not available");
    },
    store,
    login: prompter().login,
  });
  assert.doesNotThrow(() => signOut());
  assert.equal(store.get(), "");
});

test("signOut sends nothing when there is no session or none that could be sent", async () => {
  for (const token of ["", "has a space", "zero-width\u200b"]) {
    const calls = [];
    const { signOut } = createAdminApi({
      fetch: async (url) => {
        calls.push(url);
        return jsonResponse(204, undefined);
      },
      store: memoryStore(token),
      login: prompter().login,
    });
    signOut();
    await tick();
    assert.deepEqual(calls, [], JSON.stringify(token));
  }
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

// changePasswordApi answers /api/admin/password with the reply of the test.
function passwordServer(reply, { token = "sqlsess_old" } = {}) {
  const requests = [];
  const fetch = async (url, init) => {
    requests.push({ url, ...init });
    return reply(url, init);
  };
  return { fetch, requests, store: memoryStore(token) };
}

test("changing the password sends both as typed and keeps the new session", async () => {
  const server = passwordServer(() =>
    jsonResponse(200, { token: "sqlsess_new", expires_at: "2026-12-12T00:00:00Z" }),
  );
  const { changePassword } = createAdminApi({
    fetch: server.fetch,
    store: server.store,
    login: prompter().login,
  });
  // Blanks at the ends, accents and another script all belong to a password.
  const current = "  the old p\u00e4ssword  ";
  const replacement = "the new \u5bc6\u7801 password";
  assert.deepEqual(await changePassword(current, replacement), { ok: true });
  assert.deepEqual(server.requests, [
    {
      url: "/api/admin/password",
      method: "POST",
      headers: {
        Authorization: "Bearer sqlsess_old",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ current, new: replacement }),
    },
  ]);
  assert.equal(server.store.get(), "sqlsess_new");
});

test("a change that is refused tells why, and keeps the session", async () => {
  const cases = [
    // The current password was wrong. It is a 403, not a 401: a 401 would end
    // the session.
    [jsonResponse(403, { error: "the current password is incorrect" }), "forbidden", /incorrect/],
    [jsonResponse(400, { error: "invalid password: use 10 to 256 characters" }), "invalid", /10 to 256/],
    [jsonResponse(409, { error: "the password was changed by someone else in the meantime; sign in again" }), "conflict", /someone else/],
    [jsonResponse(503, { error: "the server is busy checking passwords" }, { "Retry-After": "1" }), "busy", /busy/],
    [jsonResponse(500, { error: "the password could not be saved; see the server log" }), "error", /could not be saved/],
  ];
  for (const [answer, kind, message] of cases) {
    const server = passwordServer(() => answer);
    const prompts = prompter();
    const { changePassword } = createAdminApi({
      fetch: server.fetch,
      store: server.store,
      login: prompts.login,
    });
    const result = await changePassword("the old password", "the new password");
    assert.equal(result.ok, false, kind);
    assert.equal(result.kind, kind);
    assert.match(result.message, message);
    assert.equal(server.store.get(), "sqlsess_old");
    assert.deepEqual(prompts.reasons, [], kind);
  }
});

test("a change that is locked out says how long to wait", async () => {
  const server = passwordServer(() =>
    jsonResponse(429, { error: "too many failed attempts; try again later", retry_after: 20 }, { "Retry-After": "20" }),
  );
  const { changePassword } = createAdminApi({
    fetch: server.fetch,
    store: server.store,
    login: prompter().login,
  });
  const result = await changePassword("a wrong guess here", "the new password");
  assert.equal(result.kind, "locked");
  assert.equal(result.retryAfter, 20);
  assert.equal(server.requests.length, 1);
});

test("a change that cannot reach the server says so", async () => {
  const { changePassword } = createAdminApi({
    fetch: async () => {
      throw new TypeError("Failed to fetch");
    },
    store: memoryStore("sqlsess_old"),
    login: prompter().login,
  });
  const result = await changePassword("the old password", "the new password");
  assert.equal(result.kind, "network");
});

test("a change made after the session ended asks to sign in, then goes through", async () => {
  const sent = [];
  const store = memoryStore("sqlsess_ended");
  const { login, reasons } = prompter("sqlsess_fresh");
  const { changePassword } = createAdminApi({
    fetch: async (url, init) => {
      sent.push(init.headers.Authorization);
      if (init.headers.Authorization !== "Bearer sqlsess_fresh")
        return jsonResponse(401, { error: "invalid admin token" });
      return jsonResponse(200, { token: "sqlsess_new" });
    },
    store,
    login,
  });
  assert.deepEqual(await changePassword("the old password", "the new password"), { ok: true });
  assert.deepEqual(reasons, ["invalid"]);
  assert.deepEqual(sent, ["Bearer sqlsess_ended", "Bearer sqlsess_fresh"]);
  assert.equal(store.get(), "sqlsess_new");
});

test("a change refused again after signing in says the session could not be renewed", async () => {
  const sent = [];
  const { login, reasons } = prompter("sqlsess_fresh");
  const { changePassword } = createAdminApi({
    fetch: async (url, init) => {
      sent.push(init.headers.Authorization);
      return jsonResponse(401, { error: "invalid admin token" });
    },
    store: memoryStore("sqlsess_ended"),
    login,
  });
  const result = await changePassword("the old password", "the new password");
  assert.equal(result.ok, false);
  assert.equal(result.kind, "session");
  assert.match(result.message, /sign in/i);
  assert.deepEqual(reasons, ["invalid"]);
  assert.deepEqual(sent, ["Bearer sqlsess_ended", "Bearer sqlsess_fresh"]);
});

test("a change whose sign-in was given up says the session has ended", async () => {
  const store = memoryStore("sqlsess_ended");
  const { login, reasons } = prompter(null);
  const { changePassword } = createAdminApi({
    fetch: async () => jsonResponse(401, { error: "invalid admin token" }),
    store,
    login,
  });
  const result = await changePassword("the old password", "the new password");
  assert.equal(result.ok, false);
  assert.equal(result.kind, "session");
  assert.match(result.message, /sign in/i);
  assert.deepEqual(reasons, ["invalid"]);
  assert.equal(store.get(), "");
});

// The server ends every session at the moment it takes the new password, which
// is before the reply that carries the new session reaches the page. A request
// refused in between has lost its session to the change, not to the end of a
// sign-in, and asking the user to sign in would be asking for what is on its
// way.
test("a request refused while the password is being changed waits for the new session", { timeout: 5000 }, async () => {
  const store = memoryStore("sqlsess_old");
  const sent = [];
  let finishChange;
  const { login, reasons } = prompter();
  const { api, changePassword } = createAdminApi({
    fetch: async (url, init) => {
      sent.push(url + " " + init.headers.Authorization);
      if (url === "/api/admin/password") {
        await new Promise((resolve) => {
          finishChange = resolve;
        });
        return jsonResponse(200, { token: "sqlsess_new" });
      }
      if (init.headers.Authorization === "Bearer sqlsess_old")
        return jsonResponse(401, { error: "invalid admin token" });
      return jsonResponse(200, { tokens: [] });
    },
    store,
    login,
  });
  const change = changePassword("the old password", "the new password");
  while (!finishChange) await tick();
  const listing = api("/tokens");
  for (let i = 0; i < 10; i++) await tick();
  // Refused, and waiting; not asking.
  assert.deepEqual(reasons, []);
  finishChange();
  assert.deepEqual(await change, { ok: true });
  assert.deepEqual(await listing, { tokens: [] });
  assert.deepEqual(reasons, []);
  assert.deepEqual(sent, [
    "/api/admin/password Bearer sqlsess_old",
    "/api/tokens Bearer sqlsess_old",
    "/api/tokens Bearer sqlsess_new",
  ]);
});

test("a change that failed holds nobody up afterwards", async () => {
  const store = memoryStore("sqlsess_old");
  const { login, reasons } = prompter("sqlsess_fresh");
  const { api, changePassword } = createAdminApi({
    fetch: async (url, init) => {
      if (url === "/api/admin/password")
        return jsonResponse(403, { error: "the current password is incorrect" });
      if (init.headers.Authorization === "Bearer sqlsess_fresh")
        return jsonResponse(200, { tokens: [] });
      return jsonResponse(401, { error: "invalid admin token" });
    },
    store,
    login,
  });
  assert.equal((await changePassword("a wrong guess here", "the new password")).kind, "forbidden");
  // Refused for a reason of its own: the user is asked, as ever.
  assert.deepEqual(await api("/tokens"), { tokens: [] });
  assert.deepEqual(reasons, ["invalid"]);
});

test("signing out while the password is being changed drops the reply and the new session", async () => {
  const store = memoryStore("sqlsess_old");
  let finishChange;
  const { changePassword, signOut } = createAdminApi({
    fetch: async (url) => {
      if (url === "/api/admin/logout") return jsonResponse(204, undefined);
      await new Promise((resolve) => {
        finishChange = resolve;
      });
      return jsonResponse(200, { token: "sqlsess_new" });
    },
    store,
    login: prompter().login,
  });
  const change = changePassword("the old password", "the new password");
  while (!finishChange) await tick();
  signOut();
  finishChange();
  await assert.rejects(change, SignedOut);
  assert.equal(store.get(), "");
});

// The request that waits for the new session has nothing to wait for any more:
// it must not go on to ask for a session of its own, or be sent again without
// one.
test("signing out while a request waits for the new session ends it without asking", { timeout: 5000 }, async () => {
  const store = memoryStore("sqlsess_old");
  const sent = [];
  let finishChange;
  const { login, reasons } = prompter();
  const { api, changePassword, signOut } = createAdminApi({
    fetch: async (url, init) => {
      if (url === "/api/admin/logout") return jsonResponse(204, undefined);
      sent.push(url + " " + (init.headers.Authorization ?? "-"));
      if (url === "/api/admin/password") {
        await new Promise((resolve) => {
          finishChange = resolve;
        });
        return jsonResponse(200, { token: "sqlsess_new" });
      }
      return jsonResponse(401, { error: "invalid admin token" });
    },
    store,
    login,
  });
  const change = changePassword("the old password", "the new password");
  while (!finishChange) await tick();
  const listing = api("/tokens");
  const outcomes = Promise.allSettled([change, listing]);
  for (let i = 0; i < 10; i++) await tick();
  // Refused, and waiting for the change to finish.
  assert.deepEqual(sent, [
    "/api/admin/password Bearer sqlsess_old",
    "/api/tokens Bearer sqlsess_old",
  ]);
  signOut();
  finishChange();
  const [changed, listed] = await outcomes;
  assert.ok(changed.reason instanceof SignedOut, String(changed.reason));
  assert.ok(listed.reason instanceof SignedOut, String(listed.reason));
  assert.deepEqual(reasons, []);
  assert.equal(sent.length, 2);
  assert.equal(store.get(), "");
});

// The reply to the change is read after it has arrived, which is time enough
// for the user to sign out.
test("signing out while the reply to a change is being read drops the new session", async () => {
  const store = memoryStore("sqlsess_old");
  let finishBody;
  const { changePassword, signOut } = createAdminApi({
    fetch: async (url) => {
      if (url === "/api/admin/logout") return jsonResponse(204, undefined);
      return {
        status: 200,
        ok: true,
        headers: { get: () => null },
        json: async () => {
          await new Promise((resolve) => {
            finishBody = resolve;
          });
          return { token: "sqlsess_new" };
        },
      };
    },
    store,
    login: prompter().login,
  });
  const change = changePassword("the old password", "the new password");
  const outcome = Promise.allSettled([change]);
  while (!finishBody) await tick();
  signOut();
  finishBody();
  const [changed] = await outcome;
  assert.ok(changed.reason instanceof SignedOut, String(changed.reason));
  assert.equal(store.get(), "");
});

test("a change answered without a session is a failure that keeps the old one", async () => {
  for (const data of [
    {},
    null,
    { token: "" },
    { token: 12 },
    // The browser could not send these in a header.
    { token: "sqlsess_with a space" },
    { token: "sqlsess_\u00e4\u00f6" },
  ]) {
    const server = passwordServer(() => jsonResponse(200, data));
    const { changePassword } = createAdminApi({
      fetch: server.fetch,
      store: server.store,
      login: prompter().login,
    });
    const result = await changePassword("the old password", "the new password");
    assert.equal(result.ok, false, JSON.stringify(data));
    assert.equal(result.kind, "error");
    assert.equal(server.store.get(), "sqlsess_old");
  }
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
  assert.equal(full.has(TOKEN_KEY), false);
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

test("an error says the status of the reply", async () => {
  const { api } = createAdminApi({
    fetch: async () => jsonResponse(422, { error: "cannot be shown" }),
    store: memoryStore(),
    login: prompter().login,
  });
  await assert.rejects(api("/instances/app/connection"), (error) => {
    assert.equal(error.message, "cannot be shown");
    assert.equal(error.status, 422);
    return true;
  });
});
