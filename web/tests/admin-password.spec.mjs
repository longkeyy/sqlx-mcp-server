import { test, expect } from "@playwright/test";

// The admin password of the management UI in a real browser: chosen on the
// first visit, signed in with, changed, and ended by signing out. Only /api is
// mocked, the way the server answers (its side is tested in Go); the page comes
// from the real server at BASE_URL.

const adminPassword = "correct horse battery";
// Blanks at either end are part of a password: nothing may trim them.
const spaced = "  two blanks around  ";

// mockServer answers the admin API like a server whose state is the one given:
// "setup" has no password yet, "ready" has one. calls records what the page
// sent, headers included.
async function mockServer(page, init = {}) {
  const server = {
    state: "ready",
    hasPassword: true,
    password: adminPassword,
    adminToken: "",
    statusDown: false,
    lockSeconds: 0,
    sessions: new Set(),
    issued: 0,
    calls: [],
    ...init,
  };
  const issue = () => {
    const token = "sqlsess_" + String(++server.issued).padStart(64, "0");
    server.sessions.add(token);
    return { token, expires_at: "2099-01-01T00:00:00Z" };
  };
  const bearer = (request) =>
    (request.headers().authorization ?? "").replace(/^Bearer /, "");
  await page.route("**/api/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname;
    server.calls.push({
      method: request.method(),
      path,
      url: request.url(),
      headers: request.headers(),
      body: request.postData(),
    });
    const body = () => request.postDataJSON() ?? {};
    if (path === "/api/admin/status")
      return server.statusDown
        ? route.fulfill({ status: 500, json: { error: "boom" } })
        : route.fulfill({
            json: { state: server.state, password: server.hasPassword },
          });
    if (path === "/api/admin/setup") {
      if (server.state !== "setup")
        return route.fulfill({
          status: 409,
          json: {
            error: "an admin password or ADMIN_TOKEN is already set; sign in instead",
          },
        });
      server.state = "ready";
      server.hasPassword = true;
      server.password = body().password;
      return route.fulfill({ status: 201, json: issue() });
    }
    if (path === "/api/admin/login") {
      if (server.lockSeconds)
        return route.fulfill({
          status: 429,
          headers: { "Retry-After": String(server.lockSeconds) },
          json: {
            error: "too many failed attempts; try again later",
            retry_after: server.lockSeconds,
          },
        });
      if (server.state === "setup")
        return route.fulfill({
          status: 409,
          json: { error: "no password is set yet; open the page to set one" },
        });
      const given = body().password;
      return (server.hasPassword && given === server.password) ||
        (server.adminToken && given === server.adminToken)
        ? route.fulfill({ json: issue() })
        : route.fulfill({ status: 401, json: { error: "incorrect password" } });
    }
    // Everything else needs the session that signing in gave.
    if (!server.sessions.has(bearer(request)))
      return route.fulfill({ status: 401, json: { error: "unauthorized" } });
    if (path === "/api/admin/logout") {
      server.sessions.delete(bearer(request));
      return route.fulfill({ status: 204 });
    }
    if (path === "/api/admin/password") {
      if (body().current !== server.password)
        return route.fulfill({
          status: 403,
          json: { error: "the current password is incorrect" },
        });
      server.password = body().new;
      server.sessions.clear();
      return route.fulfill({ json: issue() });
    }
    const lists = {
      "/api/instances": {
        instances: [
          { id: "app", name: "App", memo: "", source: "managed", status: "unknown" },
        ],
      },
      "/api/instances/app/test": { ok: true },
      "/api/tokens": { tokens: [] },
      "/api/settings": { default_instance: "" },
    };
    await route.fulfill({ json: lists[path] ?? {} });
  });
  return server;
}

const visit = async (page, init) => {
  const server = await mockServer(page, init);
  await page.goto(process.env.BASE_URL);
  return server;
};

// signIn types the password into the open sign-in dialog and submits it.
async function signIn(page, password = adminPassword) {
  await page.getByTestId("admin-token-input").fill(password);
  await page.getByTestId("admin-token-submit").click();
}

// stored is what this browser keeps for the page, as one text.
const stored = (page) =>
  page.evaluate(() =>
    JSON.stringify([
      Object.entries(localStorage),
      Object.entries(sessionStorage),
      document.cookie,
    ]),
  );

const sessionOf = (page) =>
  page.evaluate(() => localStorage.getItem("sqlx-admin-token"));

test("the first visit chooses the password", async ({ page }) => {
  const server = await visit(page, { state: "setup", hasPassword: false });
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Set the admin password");
  const first = page.getByTestId("admin-password-new"),
    again = page.getByTestId("admin-password-confirm"),
    submit = page.getByTestId("admin-password-submit");
  await expect(first).toHaveAccessibleName("New password");
  await expect(again).toHaveAccessibleName("Confirm password");
  await expect(first).toBeFocused();
  // The rule is shown from the start, not first as a scolding.
  await expect(page.getByTestId("admin-password-new-note")).toHaveText(
    "10 to 256 characters.",
  );
  await expect(first).toHaveAttribute(
    "aria-describedby",
    "admin-password-new-note",
  );
  await expect(submit).toBeDisabled();

  await first.fill("short");
  await expect(page.getByTestId("admin-password-new-note")).toHaveClass(
    /admin-hint/,
  );
  await expect(submit).toBeDisabled();

  await first.fill(spaced);
  // A confirmation that is the start of the password is still being typed.
  await again.fill("  two blanks");
  await expect(page.getByTestId("admin-password-confirm-note")).toHaveCount(0);
  await again.fill("another password!!");
  await expect(page.getByTestId("admin-password-confirm-note")).toHaveText(
    "The two passwords are not the same.",
  );
  await expect(again).toHaveAttribute("aria-invalid", "true");
  await expect(submit).toBeDisabled();
  await again.fill(spaced);
  await expect(submit).toBeEnabled();
  await submit.click();

  await expect(dialog).toBeHidden();
  await expect(page.getByTestId("admin-change-password")).toBeVisible();
  const setups = server.calls.filter((c) => c.path === "/api/admin/setup");
  expect(setups).toHaveLength(1);
  // Exactly as typed, blanks and all, in the body of the request alone.
  expect(JSON.parse(setups[0].body)).toEqual({ password: spaced });
  expect(setups[0].headers["content-type"]).toBe("application/json");
  expect(setups[0].headers.authorization).toBeUndefined();
  for (const call of server.calls)
    expect(JSON.stringify([call.url, call.headers]), call.path).not.toContain(
      "two blanks",
    );
  // The browser keeps the session, never the password.
  const token = await sessionOf(page);
  expect(token).toMatch(/^sqlsess_/);
  expect(await stored(page)).not.toContain("two blanks");
  // The first request went without a session and was refused; the one that
  // followed the sign-in carries it.
  const listing = server.calls.filter((c) => c.path === "/api/instances");
  expect(listing[0].headers.authorization).toBeUndefined();
  expect(listing.at(-1).headers.authorization).toBe("Bearer " + token);

  // A reload stays signed in.
  const before = server.calls.length;
  await page.reload();
  await expect(page.getByTestId("admin-change-password")).toBeVisible();
  await expect(dialog).toBeHidden();
  expect(
    server.calls.slice(before).filter((c) => c.path === "/api/admin/setup"),
  ).toHaveLength(0);
});

test("a wrong password is told, and typed again", async ({ page }) => {
  const server = await visit(page);
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Sign in");
  const field = page.getByTestId("admin-token-input");
  await expect(field).toHaveAccessibleName("Password");
  await expect(field).toBeFocused();
  await signIn(page, "not the password");
  await expect(page.getByTestId("admin-password-notice")).toHaveText(
    "Incorrect password.",
  );
  // The wrong guess goes, the cursor stays for the next one, and the requests
  // that waited for the sign-in were not told there was none.
  await expect(field).toHaveValue("");
  await expect(field).toBeFocused();
  await expect(page.getByText("Sign in to use the management UI.")).toHaveCount(0);

  await signIn(page);
  await expect(dialog).toBeHidden();
  await expect(page.getByTestId("nav-instances")).toBeVisible();
  expect(server.calls.filter((c) => c.path === "/api/admin/login")).toHaveLength(2);
});

test("Enter signs in and Escape gives up", async ({ page }) => {
  await visit(page);
  const dialog = page.getByRole("dialog");
  const field = page.getByTestId("admin-token-input");
  await expect(field).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(page.getByTestId("admin-sign-in")).toBeVisible();
  await page.getByTestId("admin-sign-in").click();
  await expect(field).toBeFocused();
  await page.keyboard.type(adminPassword);
  await page.keyboard.press("Enter");
  await expect(dialog).toBeHidden();
  await expect(page.getByTestId("admin-change-password")).toBeVisible();
});

test("too many wrong passwords make the form wait", async ({ page }) => {
  const server = await visit(page, { lockSeconds: 3 });
  await signIn(page, "a guess");
  const notice = page.getByTestId("admin-password-notice");
  await expect(notice).toContainText(/Too many failed attempts\. Try again in \d+ seconds?\./);
  // What was typed is kept, and nothing is sent again by itself: that would
  // only renew the lock.
  await expect(page.getByTestId("admin-token-input")).toHaveValue("a guess");
  await expect(page.getByTestId("admin-token-submit")).toBeDisabled();
  server.lockSeconds = 0;
  await expect(page.getByTestId("admin-token-submit")).toBeEnabled({ timeout: 8000 });
  await expect(notice).toHaveCount(0);
  expect(server.calls.filter((c) => c.path === "/api/admin/login")).toHaveLength(1);
  await page.getByTestId("admin-token-input").fill(adminPassword);
  await page.getByTestId("admin-token-submit").click();
  await expect(page.getByRole("dialog")).toBeHidden();
});

test("a server that cannot say how to sign in gets no guessed form", async ({
  page,
}) => {
  const server = await visit(page, { statusDown: true });
  await expect(page.getByTestId("admin-unavailable")).toContainText(
    "Could not check how to sign in.",
  );
  await expect(page.getByTestId("admin-token-input")).toHaveCount(0);
  await expect(page.getByTestId("admin-password-new")).toHaveCount(0);
  server.statusDown = false;
  await page.getByTestId("admin-retry").click();
  await expect(page.getByTestId("admin-token-input")).toBeVisible();
});

test("someone else chose the password first", async ({ page }) => {
  const server = await visit(page, { state: "setup", hasPassword: false });
  await expect(page.getByTestId("admin-password-new")).toBeVisible();
  // Another tab does it between the form being drawn and being sent.
  server.state = "ready";
  server.hasPassword = true;
  server.password = "the other tabs password";
  await page.getByTestId("admin-password-new").fill(adminPassword);
  await page.getByTestId("admin-password-confirm").fill(adminPassword);
  await page.getByTestId("admin-password-submit").click();
  await expect(page.getByTestId("admin-password-notice")).toHaveText(
    "Already set up. Sign in instead.",
  );
  await expect(page.getByTestId("admin-token-input")).toHaveValue("");
  await signIn(page, "the other tabs password");
  await expect(page.getByRole("dialog")).toBeHidden();
});

test("a server with only an ADMIN_TOKEN signs in with it", async ({ page }) => {
  await visit(page, {
    hasPassword: false,
    adminToken: "an-admin-token-of-the-server",
  });
  const field = page.getByTestId("admin-token-input");
  await expect(field).toHaveAccessibleName("Admin token");
  await signIn(page, "an-admin-token-of-the-server");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(page.getByTestId("nav-instances")).toBeVisible();
  // There is no password to change.
  await expect(page.getByTestId("admin-change-password")).toHaveCount(0);
});

test("changing the password replaces the session", async ({ page }) => {
  const server = await visit(page);
  await signIn(page);
  await expect(page.getByTestId("admin-change-password")).toBeVisible();
  const oldSession = await sessionOf(page);
  await page.getByTestId("admin-change-password").click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Change password");
  const current = page.getByTestId("admin-change-current"),
    next = page.getByTestId("admin-change-new"),
    again = page.getByTestId("admin-change-confirm"),
    submit = page.getByTestId("admin-change-submit");
  await expect(current).toHaveAccessibleName("Current password");
  await expect(current).toBeFocused();
  await expect(submit).toBeDisabled();

  await current.fill("not the password");
  await next.fill("a better password 1");
  await again.fill("a better password 1");
  await submit.click();
  await expect(page.getByTestId("admin-change-notice")).toHaveText(
    "The current password is incorrect.",
  );
  // Only the one that was wrong goes; the new one need not be typed again.
  await expect(current).toHaveValue("");
  await expect(next).toHaveValue("a better password 1");
  expect(await sessionOf(page)).toBe(oldSession);

  await current.fill(adminPassword);
  await submit.click();
  await expect(dialog).toBeHidden();
  await expect(page.getByTestId("admin-password-changed")).toBeVisible();
  const newSession = await sessionOf(page);
  expect(newSession).toMatch(/^sqlsess_/);
  expect(newSession).not.toBe(oldSession);
  expect([...server.sessions]).toEqual([newSession]);
  expect(await stored(page)).not.toContain("a better password");

  // The page goes on with the new session, without asking again.
  await page
    .getByTestId("instance-row-app")
    .getByTestId("instance-test")
    .click();
  await expect(page.getByTestId("instance-status")).toHaveAttribute(
    "data-status",
    "success",
  );
  await expect(page.getByRole("dialog")).toBeHidden();
  const tested = server.calls.filter((c) => c.path === "/api/instances/app/test");
  expect(tested).toHaveLength(1);
  expect(tested[0].headers.authorization).toBe("Bearer " + newSession);
});

test("signing out ends the session at the server", async ({ page }) => {
  const server = await visit(page);
  await signIn(page);
  await expect(page.getByTestId("admin-change-password")).toBeVisible();
  const session = await sessionOf(page);
  await page.getByTestId("admin-sign-out").click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await expect(page.getByTestId("admin-change-password")).toHaveCount(0);
  expect(await sessionOf(page)).toBeNull();
  await expect
    .poll(() => server.calls.filter((c) => c.path === "/api/admin/logout").length)
    .toBe(1);
  const logout = server.calls.find((c) => c.path === "/api/admin/logout");
  expect(logout.headers.authorization).toBe("Bearer " + session);
  expect(server.sessions.has(session)).toBe(false);
});
