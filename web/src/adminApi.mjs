// Calls to the management API, which needs the admin token as a bearer header.
//
// The token is sent in the Authorization header only, never in the address.
// On 401 the caller's login function asks the user for the token; requests
// that fail at the same time share that one prompt and are retried with the
// token entered.

// TOKEN_KEY is where the browser keeps the admin token until sign-out.
export const TOKEN_KEY = "sqlx-admin-token";

// AuthRequired means the user dismissed the prompt without entering a token.
export class AuthRequired extends Error {
  constructor() {
    super("The admin token is required to use the management UI.");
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
// Admin tokens are visible ASCII, and browsers refuse header values outside
// Latin-1, so a pasted token with a stray character can never be sent.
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

// createAdminApi binds the API calls to fetch, a token store and login. login
// receives "required" when no token was sent and "invalid" when the server
// refused it; it resolves with the token entered, or with nothing to cancel.
export function createAdminApi({ fetch, store, login }) {
  let prompt = null;
  // session changes on sign-out; replies to requests sent before it are
  // dropped.
  let session = 0;

  function ask(reason) {
    prompt ??= Promise.resolve()
      .then(() => login(reason))
      .finally(() => {
        prompt = null;
      });
    return prompt;
  }

  // request sends one API call and returns the response, asking for the
  // token and retrying as long as the server answers 401. A token that
  // cannot be sent counts as refused.
  async function request(path, method = "GET", body) {
    const started = session;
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
        // Another request may have signed in while this one was in flight.
        if (store.get() !== token) continue;
      }
      store.clear();
      const entered = String((await ask(token ? "invalid" : "required")) ?? "").trim();
      if (!entered) throw new AuthRequired();
      store.set(entered);
    }
  }

  // api sends one API call and returns its JSON reply; an error status
  // becomes an Error with the API's message.
  async function api(path, method = "GET", body) {
    const started = session;
    const response = await request(path, method, body);
    if (response.status === 204) return {};
    let data;
    try {
      data = await response.json();
    } catch {
      data = null;
    }
    if (session !== started) throw new SignedOut();
    if (!response.ok)
      throw Error(data?.error || `Request failed (${response.status})`);
    return data ?? {};
  }

  // signOut forgets the token. Requests still in flight then fail with
  // SignedOut instead of returning their replies.
  function signOut() {
    session++;
    store.clear();
  }

  return { api, request, signOut };
}
