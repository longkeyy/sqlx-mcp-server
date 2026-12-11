// Signing in to the management UI: what the dialog asks the server, and what it
// shows in answer. It is kept apart from the dialog so that it can be tested
// without a page.
//
// The password goes to the server in the body of a request of its own, exactly
// as typed: it is never trimmed, never put in an address and never sent as a
// header. What comes back is a session, which is what the rest of the page
// sends instead (see adminApi.mjs).
import {
  failureOf,
  isSendableToken,
  networkFailure,
  readJSON,
} from "./adminApi.mjs";
import { confirmProblem, passwordProblem } from "./passwordPolicy.mjs";

// loadStatus asks the server which form the sign-in needs. It returns
//
//	{ ok: true, state: "setup" | "ready", password: boolean }
//
// where setup means that nobody has chosen a password yet, and password
// whether there is one to sign in with or to change (a server that has only
// an ADMIN_TOKEN has none), or { ok: false, message } when that cannot be
// told. A failure is never turned into a form: offering to set a password that
// someone else has set, or to sign in where there is nothing to sign in to,
// would be a guess.
export async function loadStatus(fetch) {
  let response;
  try {
    response = await fetch("/api/admin/status", {
      method: "GET",
      headers: {},
      body: undefined,
    });
  } catch {
    return { ok: false, message: networkFailure().message };
  }
  const data = await readJSON(response);
  if (response.status !== 200)
    return {
      ok: false,
      message: `The server could not say how to sign in (${response.status}).`,
    };
  if (
    (data?.state === "setup" || data?.state === "ready") &&
    typeof data.password === "boolean"
  )
    return { ok: true, state: data.state, password: data.password };
  return {
    ok: false,
    message: "The server's answer about how to sign in was not understood.",
  };
}

// sendPassword sends password to /api/admin/setup (mode "setup", the first
// password) or /api/admin/login (mode "login") and returns { ok: true, token },
// the session, or a failure from failureOf.
export async function sendPassword(fetch, mode, password) {
  let response;
  try {
    response = await fetch("/api/admin/" + mode, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ password }),
    });
  } catch {
    return networkFailure();
  }
  const data = await readJSON(response);
  if (!response.ok) return failureOf(response, data);
  if (typeof data?.token === "string" && isSendableToken(data.token))
    return { ok: true, token: data.token };
  return {
    ok: false,
    kind: "error",
    message: "The server did not send a session. Try again.",
  };
}

// noticeOf is what a failure tells the person: its kind, its words and, for a
// lock, how long to wait.
function noticeOf(failure) {
  const { kind, message, retryAfter } = failure;
  return retryAfter === undefined
    ? { kind, message }
    : { kind, message, retryAfter };
}

// createSignIn returns the two steps of the sign-in dialog.
//
// open reads the status and returns the view the dialog starts from:
//
//	{ phase: "setup" }                  choose the first password
//	{ phase: "login", password: bool }  sign in; password is false when only an
//	                                    ADMIN_TOKEN can be signed in with
//	{ phase: "unavailable", message }   the status could not be read
//
// submit takes the view and what was typed ({ password, confirm }) and returns
// { token } when the server gave a session, or { view }, the view to show now.
// A view may carry a notice, { kind, message, retryAfter? }, for the person to
// read; a view never holds what was typed.
export function createSignIn({ fetch }) {
  async function open() {
    const status = await loadStatus(fetch);
    if (!status.ok) return { phase: "unavailable", message: status.message };
    if (status.state === "setup") return { phase: "setup" };
    return { phase: "login", password: status.password };
  }

  // Someone else got there first, or the server was reset: the form was for
  // a state that has passed. The status says which form is wanted now.
  async function switched(view, failure) {
    const next = await open();
    if (next.phase === "unavailable") return next;
    // The status does not bear the 409 out; say what the server said.
    if (next.phase === view.phase)
      return { ...next, notice: noticeOf(failure) };
    return {
      ...next,
      notice: {
        kind: "state",
        message:
          view.phase === "login"
            ? "No password is set yet. Choose one to continue."
            : "Already set up. Sign in instead.",
      },
    };
  }

  async function submit(view, input) {
    if (view.phase !== "setup" && view.phase !== "login") return { view };
    const password = input.password ?? "";
    if (view.phase === "setup") {
      const problem =
        passwordProblem(password) ||
        confirmProblem(password, input.confirm ?? "");
      if (problem)
        return {
          view: {
            ...view,
            notice: { kind: "invalid", message: problem },
          },
        };
    }
    const result = await sendPassword(fetch, view.phase, password);
    if (result.ok) return { token: result.token };
    if (result.kind === "conflict")
      return { view: await switched(view, result) };
    return { view: { ...view, notice: noticeOf(result) } };
  }

  return { open, submit };
}

// secondsLeft is how many whole seconds remain until until, a time in
// milliseconds, at now; none once it has come.
export function secondsLeft(until, now) {
  return until > now ? Math.ceil((until - now) / 1000) : 0;
}

// ended gives words the full stop they lack. The server's messages are phrases;
// the notices around them in the dialogs are sentences.
function ended(text) {
  return /[.!?]$/.test(text) ? text : text + ".";
}

// noticeView is how a notice of the dialog is shown: the kind of alert and its
// text, or null when there is nothing to show. left is the seconds left of a
// lock; a lock that has run out is gone. tokenOnly is set when the server has
// an ADMIN_TOKEN and no password, so that the wrong thing typed is called what
// it was.
export function noticeView(notice, left, { tokenOnly = false } = {}) {
  switch (notice?.kind) {
    case undefined:
      return null;
    case "locked":
      if (left <= 0) return null;
      return {
        type: "warning",
        text: `Too many failed attempts. Try again in ${left} second${left === 1 ? "" : "s"}.`,
      };
    case "incorrect":
      return {
        type: "error",
        text: tokenOnly ? "Incorrect admin token." : "Incorrect password.",
      };
    case "state":
      return { type: "info", text: ended(notice.message) };
    case "busy":
      return { type: "warning", text: ended(notice.message) };
    default:
      return { type: "error", text: ended(notice.message) };
  }
}
