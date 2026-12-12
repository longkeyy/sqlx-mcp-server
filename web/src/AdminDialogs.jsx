// The dialogs of the admin password: the one that signs in, or chooses the
// first password when there is none, and the one that changes it. What they
// ask the server, and how an answer is put into words, is in adminSession.mjs
// and adminApi.mjs; this file is what is drawn.
//
// What is typed lives in the dialog's state and nowhere else: it is not
// trimmed, not stored and not put in a view; the dialog forgets it when it
// closes.
import React, { useEffect, useRef, useState } from "react";
import { Alert, Input, Modal } from "antd";
import IconButton from "./IconButton.jsx";
import {
  PasswordIcon,
  RetryIcon,
  SaveIcon,
  SignInIcon,
  withIcon,
} from "./icons.jsx";
import { SignedOut } from "./adminApi.mjs";
import { noticeView, secondsLeft } from "./adminSession.mjs";
import {
  MAX_PASSWORD_LENGTH,
  MIN_PASSWORD_LENGTH,
  confirmProblem,
  isWellFormed,
  passwordLength,
  passwordProblem,
} from "./passwordPolicy.mjs";

const RULE = `${MIN_PASSWORD_LENGTH} to ${MAX_PASSWORD_LENGTH} characters.`;

// useSecondsLeft is the whole seconds until until, a time in milliseconds,
// counting down on screen; 0 when there is nothing to wait for.
function useSecondsLeft(until) {
  const [, redraw] = useState(0);
  useEffect(() => {
    if (!until) return undefined;
    const timer = setInterval(() => {
      redraw((n) => n + 1);
      if (Date.now() >= until) clearInterval(timer);
    }, 250);
    return () => clearInterval(timer);
  }, [until]);
  return secondsLeft(until, Date.now());
}

// lockedUntil is when a lock in a failure ends, or 0 when it is no lock.
function lockedUntil(notice) {
  return notice?.kind === "locked" ? Date.now() + notice.retryAfter * 1000 : 0;
}

// newProblem is what is wrong with a new password that is being typed. One
// that is only still short is not told off for it: the rule is on the screen.
function newProblem(password) {
  if (passwordLength(password) < MIN_PASSWORD_LENGTH && isWellFormed(password))
    return "";
  return passwordProblem(password);
}

// repeatProblem is what is wrong with the confirmation. One that is the
// beginning of the password is still being typed, and says nothing yet.
function repeatProblem(password, confirmation) {
  if (confirmation === "") return "";
  if (confirmation.length < password.length && password.startsWith(confirmation))
    return "";
  return confirmProblem(password, confirmation);
}

// Notice shows what went wrong, or why the dialog has changed, in an alert.
function Notice({ notice, left, tokenOnly, testId }) {
  const view = noticeView(notice, left, { tokenOnly });
  if (!view) return null;
  return (
    <Alert
      type={view.type}
      showIcon
      data-testid={testId}
      data-kind={notice.kind}
      message={view.text}
    />
  );
}

// PasswordField is a password field named by its label alone, not also by the
// control of antd's that shows what is typed. A rule or a problem sits under
// it, and is tied to it for screen readers.
function PasswordField({
  label,
  testId,
  value,
  onChange,
  autoComplete,
  inputRef,
  hint,
  problem,
}) {
  const note = problem || hint;
  return (
    <div className="admin-field">
      <label>
        {label}
        <Input.Password
          ref={inputRef}
          aria-label={label}
          aria-describedby={note ? testId + "-note" : undefined}
          aria-invalid={problem ? true : undefined}
          prefix={<PasswordIcon />}
          autoComplete={autoComplete}
          data-testid={testId}
          value={value}
          onChange={(event) => onChange(event.target.value)}
        />
      </label>
      {note && (
        <div
          id={testId + "-note"}
          className={problem ? "admin-problem" : "admin-hint"}
          data-testid={testId + "-note"}
        >
          {note}
        </div>
      )}
    </div>
  );
}

// SignInDialog is open while prompt is, and asks the server what is needed: a
// first password, or the password. prompt is { reason, ... } as the API's login
// sets it, flow is createSignIn's, and onSignedIn is called with the session
// that signing in obtained.
export function SignInDialog({ prompt, flow, onSignedIn, onCancel }) {
  const [view, setView] = useState(null);
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [waitUntil, setWaitUntil] = useState(0);
  const left = useSecondsLeft(waitUntil);
  const first = useRef(null);
  // turn tells which opening of the dialog an answer belongs to, so that one
  // that arrives after the dialog was closed, or opened again, is dropped.
  const turn = useRef(0);

  function check() {
    const mine = ++turn.current;
    setView(null);
    flow
      .open()
      .catch(() => ({
        phase: "unavailable",
        message: "Could not check how to sign in. Try again.",
      }))
      .then((next) => {
        if (turn.current === mine) setView(next);
      });
  }
  // One status request for each opening, however many requests were refused at
  // once: they share the prompt.
  useEffect(() => {
    turn.current++;
    setPassword("");
    setConfirm("");
    setBusy(false);
    setWaitUntil(0);
    if (prompt) check();
  }, [prompt]);

  const phase = view?.phase;
  const setup = phase === "setup";
  const tokenOnly = phase === "login" && view.password === false;
  // The form is there once the status is known; put the cursor in it.
  useEffect(() => {
    if (prompt && (phase === "setup" || phase === "login"))
      first.current?.focus();
  }, [prompt, phase]);

  const filled = setup
    ? password !== "" &&
      passwordProblem(password) === "" &&
      confirmProblem(password, confirm) === ""
    : password !== "";
  const canSubmit = !busy && left === 0 && filled;

  async function submit(event) {
    event.preventDefault();
    if (!canSubmit) return;
    const mine = turn.current;
    setBusy(true);
    let next;
    try {
      next = await flow.submit(view, { password, confirm });
    } catch {
      next = {
        view: {
          ...view,
          notice: {
            kind: "error",
            message: "Something went wrong. Try again.",
          },
        },
      };
    }
    if (turn.current !== mine) return;
    setBusy(false);
    if (next.token) {
      // Signed in: the password is not needed any more, and goes.
      setPassword("");
      setConfirm("");
      onSignedIn(next.token);
      return;
    }
    // A wrong password is typed again; so is anything typed for a form that
    // has given way to the other one.
    if (next.view.phase !== view.phase || next.view.notice?.kind === "incorrect") {
      setPassword("");
      setConfirm("");
    }
    setView(next.view);
    setWaitUntil(lockedUntil(next.view.notice));
    first.current?.focus();
  }

  return (
    <Modal
      open={!!prompt}
      title={withIcon(
        <PasswordIcon />,
        setup ? "Set the admin password" : "Sign in",
      )}
      onCancel={onCancel}
      // The dialog takes focus when it opens; hand it to the first field so
      // the user can type, or press Escape, right away.
      afterOpenChange={(open) => open && first.current?.focus()}
      footer={null}
      destroyOnHidden
    >
      {prompt?.reason === "invalid" && !setup && (
        <Alert
          type="warning"
          showIcon
          data-testid="admin-token-rejected"
          message="Your session has ended. Sign in again."
        />
      )}
      {view === null && (
        <p className="admin-hint" data-testid="admin-checking">
          Checking how to sign in…
        </p>
      )}
      {phase === "unavailable" && (
        <>
          <Alert
            type="error"
            showIcon
            data-testid="admin-unavailable"
            message="Could not check how to sign in."
            description={view.message}
          />
          <p>
            <IconButton
              data-testid="admin-retry"
              label="Try again"
              icon={<RetryIcon />}
              onClick={check}
            />
          </p>
        </>
      )}
      {setup && (
        <form onSubmit={submit}>
          <p>
            This server has no admin password yet. The first one chosen here
            protects the management UI.
          </p>
          <PasswordField
            label="New password"
            testId="admin-password-new"
            autoComplete="new-password"
            inputRef={first}
            value={password}
            onChange={setPassword}
            hint={RULE}
            problem={newProblem(password)}
          />
          <PasswordField
            label="Confirm password"
            testId="admin-password-confirm"
            autoComplete="new-password"
            value={confirm}
            onChange={setConfirm}
            problem={repeatProblem(password, confirm)}
          />
          <Notice
            notice={view.notice}
            left={left}
            testId="admin-password-notice"
          />
          <p className="admin-hint">
            Only a hash of it is kept on the server. This browser keeps a
            session, not the password, until you sign out.
          </p>
          <IconButton
            type="primary"
            htmlType="submit"
            loading={busy}
            disabled={!canSubmit}
            data-testid="admin-password-submit"
            label="Set password"
            icon={<SaveIcon />}
          />
        </form>
      )}
      {phase === "login" && (
        <form onSubmit={submit}>
          {tokenOnly && (
            <p>
              This server has no admin password. Sign in with its ADMIN_TOKEN.
            </p>
          )}
          <PasswordField
            label={tokenOnly ? "Admin token" : "Password"}
            testId="admin-token-input"
            autoComplete="current-password"
            inputRef={first}
            value={password}
            onChange={setPassword}
          />
          <Notice
            notice={view.notice}
            left={left}
            tokenOnly={tokenOnly}
            testId="admin-password-notice"
          />
          <p className="admin-hint">
            This browser keeps a session, not the {tokenOnly ? "token" : "password"},
            until you sign out.
          </p>
          <IconButton
            type="primary"
            htmlType="submit"
            loading={busy}
            disabled={!canSubmit}
            data-testid="admin-token-submit"
            label="Sign in"
            icon={<SignInIcon />}
          />
        </form>
      )}
    </Modal>
  );
}

// ChangePasswordDialog is open while open is. changePassword is the one of
// createAdminApi, onChanged is called once the password has been changed and
// onClose when the dialog is dismissed.
export function ChangePasswordDialog({
  open,
  changePassword,
  onChanged,
  onClose,
}) {
  const [current, setCurrent] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [notice, setNotice] = useState(null);
  const [busy, setBusy] = useState(false);
  const [waitUntil, setWaitUntil] = useState(0);
  const left = useSecondsLeft(waitUntil);
  const first = useRef(null);
  const turn = useRef(0);

  useEffect(() => {
    turn.current++;
    setCurrent("");
    setPassword("");
    setConfirm("");
    setNotice(null);
    setBusy(false);
    setWaitUntil(0);
  }, [open]);

  const canSubmit =
    !busy &&
    left === 0 &&
    current !== "" &&
    password !== "" &&
    passwordProblem(password) === "" &&
    confirmProblem(password, confirm) === "";

  async function submit(event) {
    event.preventDefault();
    if (!canSubmit) return;
    const mine = turn.current;
    setBusy(true);
    let result;
    try {
      result = await changePassword(current, password);
    } catch (error) {
      if (turn.current !== mine) return;
      // Signed out meanwhile: the page has moved on to the sign-in.
      if (error instanceof SignedOut) {
        onClose();
        return;
      }
      result = { ok: false, kind: "error", message: error.message };
    }
    if (turn.current !== mine) return;
    setBusy(false);
    if (result.ok) {
      onChanged();
      return;
    }
    // A wrong current password is typed again.
    if (result.kind === "forbidden") setCurrent("");
    setNotice(result);
    setWaitUntil(lockedUntil(result));
    first.current?.focus();
  }

  return (
    <Modal
      open={open}
      title={withIcon(<PasswordIcon />, "Change password")}
      onCancel={onClose}
      afterOpenChange={(opened) => opened && first.current?.focus()}
      footer={null}
      destroyOnHidden
    >
      <form onSubmit={submit}>
        <PasswordField
          label="Current password"
          testId="admin-change-current"
          autoComplete="current-password"
          inputRef={first}
          value={current}
          onChange={setCurrent}
        />
        <PasswordField
          label="New password"
          testId="admin-change-new"
          autoComplete="new-password"
          value={password}
          onChange={setPassword}
          hint={RULE}
          problem={newProblem(password)}
        />
        <PasswordField
          label="Confirm new password"
          testId="admin-change-confirm"
          autoComplete="new-password"
          value={confirm}
          onChange={setConfirm}
          problem={repeatProblem(password, confirm)}
        />
        <Notice notice={notice} left={left} testId="admin-change-notice" />
        <p className="admin-hint">
          Every other session is signed out; this one stays.
        </p>
        <IconButton
          type="primary"
          htmlType="submit"
          loading={busy}
          disabled={!canSubmit}
          data-testid="admin-change-submit"
          label="Change password"
          icon={<SaveIcon />}
        />
      </form>
    </Modal>
  );
}
