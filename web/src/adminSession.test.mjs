import test from "node:test";
import assert from "node:assert/strict";
import {
  createSignIn,
  loadStatus,
  noticeView,
  secondsLeft,
  sendPassword,
} from "./adminSession.mjs";

const session = "sqlsess_" + "ab".repeat(32);

// reply is a response as fetch returns it, with the parts the client reads.
function reply(status, data, headers = {}) {
  const lower = Object.fromEntries(
    Object.entries(headers).map(([name, value]) => [name.toLowerCase(), value]),
  );
  return {
    status,
    ok: status >= 200 && status < 300,
    headers: { get: (name) => lower[name.toLowerCase()] ?? null },
    json: async () => {
      if (data === undefined) throw new SyntaxError("Unexpected token <");
      return data;
    },
  };
}

// scripted answers the requests it gets with replies, in order, and records
// them. A reply that is an Error makes the request fail the way a lost
// connection does. A request with no reply left fails the test, so a client
// that asks more than it should cannot go unnoticed.
function scripted(...replies) {
  const requests = [];
  const fetch = async (url, init = {}) => {
    requests.push({ url, ...init });
    if (replies.length === 0) throw Error("unexpected request to " + url);
    const next = replies.shift();
    if (next instanceof Error) throw next;
    return next;
  };
  return { fetch, requests };
}

const lost = () => new TypeError("Failed to fetch");
const issued = (status = 200) => reply(status, { token: session, expires_at: "2026-12-12T00:00:00Z" });

test("the status says which form to show", async () => {
  for (const [data, expected] of [
    [{ state: "setup", password: false }, { ok: true, state: "setup", password: false }],
    [{ state: "ready", password: true }, { ok: true, state: "ready", password: true }],
    // ADMIN_TOKEN alone: there is something to sign in with, and no password.
    [{ state: "ready", password: false }, { ok: true, state: "ready", password: false }],
  ]) {
    const server = scripted(reply(200, data));
    assert.deepEqual(await loadStatus(server.fetch), expected);
    assert.deepEqual(server.requests, [
      { url: "/api/admin/status", method: "GET", headers: {}, body: undefined },
    ]);
  }
});

// A page that guessed a form would either offer to set a password somebody
// else has set, or ask to sign in where there is nothing to sign in to.
test("a status that cannot be read is a failure, never a form", async () => {
  for (const answer of [
    lost(),
    reply(500, { error: "boom" }),
    reply(503, undefined),
    reply(401, { error: "admin token required" }),
    reply(200, undefined),
    reply(200, null),
    reply(200, {}),
    reply(200, { state: "weird", password: true }),
    reply(200, { state: "setup" }),
    reply(200, { state: "ready", password: "yes" }),
    // Not an answer to the question, whatever it looks like.
    reply(500, { state: "ready", password: true }),
    reply(404, { state: "setup", password: false }),
    reply(202, { state: "ready", password: true }),
    reply(401, { state: "ready", password: true }),
  ]) {
    const result = await loadStatus(scripted(answer).fetch);
    assert.equal(result.ok, false, String(answer.status ?? answer));
    assert.equal(typeof result.message, "string");
    assert.notEqual(result.message, "");
    assert.equal("state" in result, false);
  }
});

test("the password is sent as typed, in the body, and nowhere else", async () => {
  // Blanks at both ends, accents, other scripts and an emoji: all of it is the
  // password.
  const password = "  p\u00e4ssw\u00f6rd \u5bc6\u7801 \u{1f600}  ";
  for (const [mode, status] of [
    ["setup", 201],
    ["login", 200],
  ]) {
    const server = scripted(issued(status));
    assert.deepEqual(await sendPassword(server.fetch, mode, password), {
      ok: true,
      token: session,
    });
    assert.deepEqual(server.requests, [
      {
        url: "/api/admin/" + mode,
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ password }),
      },
    ]);
    assert.equal(JSON.parse(server.requests[0].body).password, password);
  }
});

test("a refused password is told apart from the other failures", async () => {
  const cases = [
    {
      answer: reply(401, { error: "incorrect password" }),
      kind: "incorrect",
      message: /incorrect/i,
    },
    {
      answer: reply(400, { error: "invalid password: use 10 to 256 characters" }),
      kind: "invalid",
      message: /^Invalid password: use 10 to 256 characters$/,
    },
    {
      answer: reply(403, { error: "open this page by localhost or an IP address" }),
      kind: "forbidden",
      message: /localhost/,
    },
    {
      answer: reply(409, { error: "an admin password or ADMIN_TOKEN is already set; sign in instead" }),
      kind: "conflict",
      message: /already set/,
    },
    {
      answer: reply(413, { error: "request body too large" }),
      kind: "error",
      message: /too large/,
    },
    {
      answer: reply(415, { error: "Content-Type must be application/json" }),
      kind: "error",
      message: /Content-Type/,
    },
    {
      answer: reply(500, { error: "the password could not be saved; see the server log" }),
      kind: "error",
      message: /could not be saved/,
    },
    // A proxy's page, not the API's.
    { answer: reply(502, undefined), kind: "error", message: /\(502\)/ },
    { answer: lost(), kind: "network", message: /reach the server/i },
  ];
  for (const { answer, kind, message } of cases) {
    const result = await sendPassword(scripted(answer).fetch, "login", "a password");
    assert.equal(result.ok, false, kind);
    assert.equal(result.kind, kind, JSON.stringify(result));
    assert.match(result.message, message);
    assert.equal("token" in result, false);
  }
});

test("a lock says how long to wait, from the body or from the header", async () => {
  const body = { error: "too many failed attempts; try again later", retry_after: 7 };
  for (const [answer, seconds] of [
    [reply(429, body, { "Retry-After": "7" }), 7],
    [reply(429, body), 7],
    [reply(429, { error: "too many failed attempts" }, { "Retry-After": "42" }), 42],
    // The longest lock the server sets is five minutes.
    [reply(429, { retry_after: 300 }, { "Retry-After": "300" }), 300],
    // No usable number: wait a while rather than at once, which is what
    // renews the lock.
    [reply(429, { error: "slow down" }), 30],
    [reply(429, { retry_after: "soon" }, { "Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT" }), 30],
    [reply(429, { retry_after: 0 }), 30],
    [reply(429, { retry_after: -5 }), 30],
    // Whole seconds only; the header is then what is left to go by.
    [reply(429, { retry_after: 1.5 }), 30],
    [reply(429, { retry_after: 1.5 }, { "Retry-After": "9" }), 9],
    [reply(429, { retry_after: "7" }, { "Retry-After": "9" }), 9],
    // No wait is no answer either.
    [reply(429, {}, { "Retry-After": "0" }), 30],
    [reply(429, { retry_after: 0 }, { "Retry-After": "0" }), 30],
    [reply(429, {}, { "Retry-After": "-3" }), 30],
    [reply(429, {}, { "Retry-After": "2.5" }), 30],
    [reply(429, {}, { "Retry-After": " 11 " }), 11],
  ]) {
    const result = await sendPassword(scripted(answer).fetch, "login", "a password");
    assert.equal(result.kind, "locked");
    assert.equal(result.retryAfter, seconds, JSON.stringify([answer.status, seconds]));
    assert.equal(typeof result.message, "string");
  }
});

test("a busy server asks for a short wait and is no wrong password", async () => {
  const result = await sendPassword(
    scripted(reply(503, { error: "the server is busy checking passwords; try again in a moment" }, { "Retry-After": "1" })).fetch,
    "login",
    "a password",
  );
  assert.equal(result.kind, "busy");
  assert.equal(result.retryAfter, 1);
  assert.match(result.message, /busy/);
});

test("a busy server that does not say how long is given a short wait", async () => {
  for (const answer of [
    reply(503, { error: "the server is busy" }),
    reply(503, undefined),
    reply(503, { retry_after: 0 }, { "Retry-After": "0" }),
  ]) {
    const result = await sendPassword(scripted(answer).fetch, "login", "a password");
    assert.equal(result.kind, "busy");
    assert.equal(result.retryAfter, 1);
  }
  const given = await sendPassword(
    scripted(reply(503, { retry_after: 4 }, { "Retry-After": "2" })).fetch,
    "login",
    "a password",
  );
  assert.equal(given.retryAfter, 4);
});

test("a sign-in reply without a usable session is a failure", async () => {
  for (const data of [
    undefined,
    null,
    {},
    { token: "" },
    { token: 12 },
    // The browser could not send it in a header.
    { token: "sqlsess_\u00e4\u00f6" },
    { token: "has space" },
  ]) {
    const result = await sendPassword(scripted(reply(200, data)).fetch, "login", "a password");
    assert.equal(result.ok, false, JSON.stringify(data));
    assert.equal(result.kind, "error");
    assert.equal("token" in result, false);
  }
});

test("opening the dialog reads the status once and picks the form", async () => {
  for (const [data, view] of [
    [{ state: "setup", password: false }, { phase: "setup" }],
    [{ state: "ready", password: true }, { phase: "login", password: true }],
    [{ state: "ready", password: false }, { phase: "login", password: false }],
  ]) {
    const server = scripted(reply(200, data));
    assert.deepEqual(await createSignIn({ fetch: server.fetch }).open(), view);
    assert.equal(server.requests.length, 1);
  }
  const unavailable = await createSignIn({ fetch: scripted(lost()).fetch }).open();
  assert.equal(unavailable.phase, "unavailable");
  assert.match(unavailable.message, /reach the server/i);
});

test("a wrong password leaves the dialog open, with its form, and keeps nothing typed", async () => {
  const typed = "the-wrong-password-1";
  const server = scripted(
    reply(200, { state: "ready", password: true }),
    reply(401, { error: "incorrect password" }),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const view = await signIn.open();
  const next = await signIn.submit(view, { password: typed });
  assert.equal("token" in next, false);
  assert.equal(next.view.phase, "login");
  assert.equal(next.view.password, true);
  assert.equal(next.view.notice.kind, "incorrect");
  assert.equal(JSON.stringify(next).includes(typed), false);
});

test("a right password hands over the session", async () => {
  const server = scripted(
    reply(200, { state: "ready", password: true }),
    issued(),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const next = await signIn.submit(await signIn.open(), { password: "the right password" });
  assert.deepEqual(next, { token: session });
  assert.equal(server.requests[1].url, "/api/admin/login");
});

// Whatever ADMIN_TOKEN is, it is typed into the same field and sent the same way.
test("a server with only ADMIN_TOKEN is signed in to through the same request", async () => {
  const server = scripted(
    reply(200, { state: "ready", password: false }),
    issued(),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const view = await signIn.open();
  assert.equal(view.password, false);
  assert.deepEqual(await signIn.submit(view, { password: "adm1n-t0ken-0123456789" }), { token: session });
  assert.equal(server.requests[1].url, "/api/admin/login");
  assert.equal(JSON.parse(server.requests[1].body).password, "adm1n-t0ken-0123456789");
});

test("a new password is checked before anything is sent", async () => {
  const server = scripted(reply(200, { state: "setup", password: false }));
  const signIn = createSignIn({ fetch: server.fetch });
  const view = await signIn.open();
  for (const [input, notice] of [
    [{ password: "short", confirm: "short" }, /10/],
    [{ password: "a".repeat(257), confirm: "a".repeat(257) }, /256/],
    [{ password: "long enough password", confirm: "long enough passwore" }, /same/i],
    [{ password: "long enough password", confirm: "" }, /same/i],
    [{ password: "long enough password" }, /same/i],
  ]) {
    const next = await signIn.submit(view, input);
    assert.equal("token" in next, false);
    assert.equal(next.view.phase, "setup");
    assert.equal(next.view.notice.kind, "invalid");
    assert.match(next.view.notice.message, notice);
  }
  // Only the status was asked for.
  assert.equal(server.requests.length, 1);
});

test("setting the first password sends the password once, without its confirmation", async () => {
  const server = scripted(reply(200, { state: "setup", password: false }), issued(201));
  const signIn = createSignIn({ fetch: server.fetch });
  const view = await signIn.open();
  const password = " a first password ";
  assert.deepEqual(await signIn.submit(view, { password, confirm: password }), { token: session });
  assert.equal(server.requests[1].url, "/api/admin/setup");
  assert.deepEqual(JSON.parse(server.requests[1].body), { password });
});

// Two browsers can open the page at once; the second one to answer finds
// the state changed and has to be shown the other form, not an error.
test("a login that finds no password switches to the form that sets one", async () => {
  const server = scripted(
    reply(200, { state: "ready", password: true }),
    reply(409, { error: "no password is set yet; open the page to set one" }),
    reply(200, { state: "setup", password: false }),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const next = await signIn.submit(await signIn.open(), { password: "typed in a hurry" });
  assert.equal(next.view.phase, "setup");
  assert.equal(next.view.notice.kind, "state");
  assert.match(next.view.notice.message, /no password/i);
  assert.deepEqual(
    server.requests.map((r) => r.url),
    ["/api/admin/status", "/api/admin/login", "/api/admin/status"],
  );
});

test("a setup that finds a password set switches to the form that signs in", async () => {
  const server = scripted(
    reply(200, { state: "setup", password: false }),
    reply(409, { error: "an admin password or ADMIN_TOKEN is already set; sign in instead" }),
    reply(200, { state: "ready", password: true }),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const password = "my chosen password";
  const next = await signIn.submit(await signIn.open(), { password, confirm: password });
  assert.equal(next.view.phase, "login");
  assert.equal(next.view.password, true);
  assert.equal(next.view.notice.kind, "state");
  assert.match(next.view.notice.message, /already/i);
  assert.equal(JSON.stringify(next).includes(password), false);
});

// The status is read again to see which form is wanted. When it says what the
// form already was, the 409 is the only news there is.
test("a 409 that the status does not bear out keeps the form and says what the server said", async () => {
  for (const [status, words, wanted] of [
    [
      { state: "ready", password: true },
      "no password is set yet; open the page to set one",
      "No password is set yet; open the page to set one",
    ],
    [
      { state: "setup", password: false },
      "an admin password or ADMIN_TOKEN is already set; sign in instead",
      "An admin password or ADMIN_TOKEN is already set; sign in instead",
    ],
  ]) {
    const server = scripted(
      reply(200, status),
      reply(409, { error: words }),
      reply(200, status),
    );
    const signIn = createSignIn({ fetch: server.fetch });
    const view = await signIn.open();
    const typed = "typed in a hurry";
    const next = await signIn.submit(view, { password: typed, confirm: typed });
    assert.equal(next.view.phase, view.phase);
    assert.equal(next.view.password, view.password);
    assert.equal(next.view.notice.kind, "conflict");
    assert.equal(next.view.notice.message, wanted);
    assert.equal(JSON.stringify(next).includes(typed), false);
  }
});

test("when the state cannot be read again after a 409, the form is not guessed", async () => {
  const server = scripted(
    reply(200, { state: "ready", password: true }),
    reply(409, { error: "no password is set yet" }),
    lost(),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const next = await signIn.submit(await signIn.open(), { password: "typed in a hurry" });
  assert.equal(next.view.phase, "unavailable");
});

test("a lock keeps the form and says how long it lasts", async () => {
  const server = scripted(
    reply(200, { state: "ready", password: true }),
    reply(429, { error: "too many failed attempts; try again later", retry_after: 12 }, { "Retry-After": "12" }),
  );
  const signIn = createSignIn({ fetch: server.fetch });
  const next = await signIn.submit(await signIn.open(), { password: "guess number six" });
  assert.equal(next.view.phase, "login");
  assert.equal(next.view.notice.kind, "locked");
  assert.equal(next.view.notice.retryAfter, 12);
  // Nothing is retried by itself: that would only renew the lock.
  assert.equal(server.requests.length, 2);
});

test("a lost connection keeps the form and says so", async () => {
  const server = scripted(reply(200, { state: "ready", password: true }), lost());
  const signIn = createSignIn({ fetch: server.fetch });
  const next = await signIn.submit(await signIn.open(), { password: "a password to try" });
  assert.equal(next.view.phase, "login");
  assert.equal(next.view.notice.kind, "network");
});

test("an unavailable dialog sends no password", async () => {
  const server = scripted(lost());
  const signIn = createSignIn({ fetch: server.fetch });
  const view = await signIn.open();
  const next = await signIn.submit(view, { password: "a password to try" });
  assert.deepEqual(next, { view });
  assert.equal(server.requests.length, 1);
});

test("a lock counts down in whole seconds, rounded up, and ends", () => {
  assert.equal(secondsLeft(10_000, 0), 10);
  assert.equal(secondsLeft(10_000, 9_001), 1);
  assert.equal(secondsLeft(10_000, 9_999), 1);
  assert.equal(secondsLeft(10_000, 10_000), 0);
  assert.equal(secondsLeft(10_000, 12_000), 0);
  assert.equal(secondsLeft(0, 5), 0);
});

test("a notice is shown as the kind of alert it is", () => {
  assert.equal(noticeView(undefined, 0), null);
  assert.equal(noticeView(null, 0), null);
  assert.deepEqual(noticeView({ kind: "incorrect", message: "Incorrect password" }, 0), {
    type: "error",
    text: "Incorrect password.",
  });
  // The thing typed is what it is: a token, where there is no password.
  assert.deepEqual(
    noticeView({ kind: "incorrect", message: "Incorrect password" }, 0, { tokenOnly: true }),
    { type: "error", text: "Incorrect admin token." },
  );
  assert.deepEqual(noticeView({ kind: "state", message: "Already set up. Sign in instead." }, 0), {
    type: "info",
    text: "Already set up. Sign in instead.",
  });
  assert.deepEqual(noticeView({ kind: "busy", message: "The server is busy" }, 0), {
    type: "warning",
    text: "The server is busy.",
  });
  for (const kind of ["invalid", "forbidden", "network", "error", "session"])
    assert.deepEqual(noticeView({ kind, message: "Words of " + kind }, 0), {
      type: "error",
      text: "Words of " + kind + ".",
    });
});

test("the server's words end like a sentence, once", () => {
  const said = (message) => noticeView({ kind: "forbidden", message }, 0).text;
  assert.equal(said("The current password is incorrect"), "The current password is incorrect.");
  assert.equal(said("Use at least 10 characters."), "Use at least 10 characters.");
  assert.equal(said("Is the server there?"), "Is the server there?");
  assert.equal(said("Stop!"), "Stop!");
});

test("a lock shows the seconds left and disappears when they are used up", () => {
  const lock = { kind: "locked", message: "Too many failed attempts", retryAfter: 5 };
  assert.deepEqual(noticeView(lock, 5), {
    type: "warning",
    text: "Too many failed attempts. Try again in 5 seconds.",
  });
  assert.equal(noticeView(lock, 1).text, "Too many failed attempts. Try again in 1 second.");
  assert.equal(noticeView(lock, 0), null);
});
