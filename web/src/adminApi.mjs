// Calls to the management API, which needs a session as a bearer header.
//
// A session is what signing in with the admin password gives (see
// adminSession.mjs); the page keeps it until sign-out. The ADMIN_TOKEN of a
// server that has one is accepted in its place, so a token kept by an earlier
// sign-in still works. The credential is sent in the Authorization header
// only, never in the address.
//
// On 401 the caller's login function signs the user in; requests that fail at
// the same time share that one sign-in and are retried with the session it
// obtained, once. A session that is refused right after it was issued is
// reported, not asked for again, so that a fault of the server cannot become a
// dialog that comes back for ever.

// TOKEN_KEY is where the browser keeps the session until sign-out. The key is
// the one earlier versions kept the admin token under: an ADMIN_TOKEN stored
// by one of them is still good, and any other token is refused once and
// replaced by the sign-in.
export const TOKEN_KEY = "sqlx-admin-token";

// AuthRequired means the user dismissed the sign-in without signing in.
export class AuthRequired extends Error {
  constructor() {
    super("Sign in to use the management UI.");
    this.name = "AuthRequired";
  }
}

// SignedOut means the user signed out while the request was in flight; its
// reply is dropped.
export class SignedOut extends Error {
  constructor() {
    super("Signed out.");
    this.name = "SignedOut";
  }
}

// isSendableToken reports whether token can go in the Authorization header.
// Sessions and admin tokens are visible ASCII, and browsers refuse header
// values outside Latin-1, so a stored token with a stray character can never
// be sent. A password is not a token: it travels in a JSON body and may hold
// any character.
export function isSendableToken(token) {
  return /^[\x21-\x7e]+$/.test(token);
}

// storageTokenStore keeps the token in storage (localStorage in the browser).
// When storage is missing, refuses access or refuses the write (full or
// read-only), the token lasts until the page is closed instead.
export function storageTokenStore(storage) {
  let memory = "";
  // inMemory is set while storage refuses to keep the token.
  let inMemory = false;
  return {
    get() {
      if (inMemory) return memory;
      try {
        return storage.getItem(TOKEN_KEY) || "";
      } catch {
        return memory;
      }
    },
    set(token) {
      memory = token;
      try {
        storage.setItem(TOKEN_KEY, token);
        inMemory = false;
      } catch {
        // Kept in memory only; an older stored token must not come back.
        inMemory = true;
        try {
          storage.removeItem(TOKEN_KEY);
        } catch {
          // Nothing more to do.
        }
      }
    },
    clear() {
      memory = "";
      try {
        storage.removeItem(TOKEN_KEY);
      } catch {
        // Nothing stored.
      }
    },
  };
}

// readJSON returns the JSON body of a response, or null when it has none the
// browser can read (a proxy's page, an empty reply).
export async function readJSON(response) {
  try {
    return await response.json();
  } catch {
    return null;
  }
}

// networkFailure is the failure of a request that got no reply.
export function networkFailure() {
  return {
    ok: false,
    kind: "network",
    message: "Could not reach the server. Check the connection and try again.",
  };
}

// The wait to show when a reply gives none: a client that is told to wait and
// is not told how long should wait a while rather than at once, which is what
// renews a lock.
const LOCK_WAIT_SECONDS = 30;
const BUSY_WAIT_SECONDS = 1;

// secondsToWait is the wait a reply asks for, in whole seconds: the
// retry_after of its body, else its Retry-After header, else fallback.
function secondsToWait(response, data, fallback) {
  if (Number.isInteger(data?.retry_after) && data.retry_after > 0)
    return data.retry_after;
  const header = response.headers?.get?.("Retry-After");
  if (typeof header === "string" && /^\d+$/.test(header.trim())) {
    const seconds = Number(header);
    if (seconds > 0) return seconds;
  }
  return fallback;
}

// sentence turns a message of the API, which starts in lower case, into one
// that starts a sentence.
function sentence(text) {
  return text ? text[0].toUpperCase() + text.slice(1) : text;
}

// failureOf describes a reply that refused a sign-in, a first password or a
// change of password, so that the form can tell the person what to do. kind
// is one of
//
//	invalid    400: the password breaks a rule
//	incorrect  401: the password is not the one set
//	forbidden  403: not allowed; a wrong current password, or a Host that may
//	           not set the first one
//	conflict   409: the state is not what the form assumed
//	locked     429: too many wrong passwords; retryAfter is the wait in seconds
//	busy       503: the server is checking other passwords; retryAfter as well
//	error      anything else
//
// message is the API's own words, which say what is wrong without repeating
// anything typed.
export function failureOf(response, data) {
  const said = typeof data?.error === "string" ? data.error.trim() : "";
  const message = sentence(said) || `Request failed (${response.status})`;
  switch (response.status) {
    case 400:
      return { ok: false, kind: "invalid", message };
    case 401:
      return { ok: false, kind: "incorrect", message };
    case 403:
      return { ok: false, kind: "forbidden", message };
    case 409:
      return { ok: false, kind: "conflict", message };
    case 429:
      return {
        ok: false,
        kind: "locked",
        message,
        retryAfter: secondsToWait(response, data, LOCK_WAIT_SECONDS),
      };
    case 503:
      return {
        ok: false,
        kind: "busy",
        message,
        retryAfter: secondsToWait(response, data, BUSY_WAIT_SECONDS),
      };
    default:
      return { ok: false, kind: "error", message };
  }
}

// createAdminApi binds the API calls to fetch, a token store and login. login
// receives "required" when no session was sent and "invalid" when the server
// refused the one sent; it resolves with the session that signing in obtained,
// or with nothing when the user gave up.
export function createAdminApi({ fetch, store, login }) {
  let prompt = null;
  // session changes on sign-out; replies to requests sent before it are
  // dropped.
  let session = 0;
  // swap is the change of password in flight, if any. The server ends every
  // session at the moment it takes the new password, which is before the
  // reply that carries the new session has reached the page.
  let swap = null;

  function ask(reason) {
    prompt ??= Promise.resolve()
      .then(() => login(reason))
      .finally(() => {
        prompt = null;
      });
    return prompt;
  }

  // send sends one API call and returns the response, signing in and
  // retrying as long as the server answers 401, once after each sign-in. A
  // token that cannot be sent counts as refused. own is the change of password
  // that makes this call, which does not wait for itself.
  async function send(path, method = "GET", body, own = null) {
    const started = session;
    // replaced is set once the credential has been replaced while this call
    // was under way, by its own sign-in or by another's. A refusal after that
    // is reported: a new session that is refused at once will not be mended by
    // asking for another.
    let replaced = false;
    for (;;) {
      const token = store.get();
      if (!token || isSendableToken(token)) {
        const headers = {};
        if (token) headers.Authorization = "Bearer " + token;
        if (body !== undefined) headers["Content-Type"] = "application/json";
        const response = await fetch("/api" + path, {
          method,
          headers,
          body: body === undefined ? undefined : JSON.stringify(body),
        });
        if (session !== started) throw new SignedOut();
        if (response.status !== 401) return response;
        // A session ended by a change of password is replaced as soon as the
        // reply to the change arrives; there is nothing to sign in to.
        if (swap && swap !== own) {
          await swap.done;
          if (session !== started) throw new SignedOut();
        }
        // Another request may have signed in while this one was in flight.
        const current = store.get();
        if (current !== token) {
          if (current) replaced = true;
          continue;
        }
        if (replaced) return response;
      }
      store.clear();
      const entered = String((await ask(token ? "invalid" : "required")) ?? "");
      if (!entered) throw new AuthRequired();
      store.set(entered);
      replaced = true;
    }
  }

  const request = (path, method, body) => send(path, method, body);

  // api sends one API call and returns its JSON reply; an error status
  // becomes an Error with the API's message and the status.
  async function api(path, method = "GET", body) {
    const started = session;
    const response = await request(path, method, body);
    if (response.status === 204) return {};
    const data = await readJSON(response);
    if (session !== started) throw new SignedOut();
    if (!response.ok)
      throw Object.assign(
        Error(data?.error || `Request failed (${response.status})`),
        { status: response.status },
      );
    return data ?? {};
  }

  // changePassword replaces the password of the signed-in administrator with
  // replacement, given the current one. It returns { ok: true } and keeps the
  // session that the server issues with the new password, since every other
  // session is ended; or a failure from failureOf, with the kind "session" for
  // a session that has ended and could not be renewed, and "network" for a
  // request that got no reply.
  async function changePassword(current, replacement) {
    const started = session;
    let release;
    const own = {
      done: new Promise((resolve) => {
        release = resolve;
      }),
    };
    swap = own;
    try {
      let response;
      try {
        response = await send(
          "/admin/password",
          "POST",
          { current, new: replacement },
          own,
        );
      } catch (error) {
        if (error instanceof SignedOut) throw error;
        if (error instanceof AuthRequired)
          return {
            ok: false,
            kind: "session",
            message: "Sign in again to change the password.",
          };
        return networkFailure();
      }
      const data = await readJSON(response);
      if (session !== started) throw new SignedOut();
      if (response.status === 401)
        return {
          ok: false,
          kind: "session",
          message: "Your session has ended. Sign in again, then change the password.",
        };
      if (!response.ok) return failureOf(response, data);
      if (typeof data?.token !== "string" || !isSendableToken(data.token))
        return {
          ok: false,
          kind: "error",
          message: "The server did not send a new session. Sign in again.",
        };
      store.set(data.token);
      return { ok: true };
    } finally {
      if (swap === own) swap = null;
      release();
    }
  }

  // signOut forgets the session and tells the server to end it. Requests still
  // in flight then fail with SignedOut instead of returning their replies. The
  // message is a courtesy and is sent on its own: whether it arrives or not,
  // this browser has forgotten the session, and signing in to sign out would
  // be absurd.
  function signOut() {
    const token = store.get();
    session++;
    store.clear();
    if (!token || !isSendableToken(token)) return;
    try {
      fetch("/api/admin/logout", {
        method: "POST",
        headers: { Authorization: "Bearer " + token },
      }).catch(() => {});
    } catch {
      // Nothing to tell.
    }
  }

  return { api, request, signOut, changePassword };
}
