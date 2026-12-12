import { test, expect } from "@playwright/test";
import { TOKEN_KEY } from "../src/adminApi.mjs";
test("structured connection defaults, paste, generated identity and editing", async ({
  page,
}) => {
  const records = [];
  // What the connection route shows of each saved DSN: no password.
  const shown = {};
  let last;
  await page.route("**/api/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url());
    let data = {};
    if (u.pathname === "/api/instances" && r.method() === "GET")
      data = { instances: records };
    else if (u.pathname === "/api/tokens") data = { tokens: [] };
    else if (u.pathname === "/api/settings") data = { default_instance: "" };
    else if (u.pathname.endsWith("/connection") && r.method() === "GET")
      data = shown[u.pathname.split("/")[3]];
    else if (r.method() === "POST") {
      last = r.postDataJSON();
      records.push({
        id: last.id,
        name: last.name,
        memo: "",
        source: "managed",
      });
      shown[last.id] = {
        dsn: last.dsn.replace(/^([a-z]+:\/\/[^:@/]*):[^@]*@/, "$1@"),
        has_secret: /^[a-z]+:\/\/[^:@/]*:[^@]+@/.test(last.dsn),
      };
      data = records.at(-1);
    } else if (r.method() === "PATCH") {
      last = r.postDataJSON();
      data = records[0];
    }
    await route.fulfill({
      json: data,
      status: r.method() === "POST" ? 201 : 200,
    });
  });
  await page.goto(process.env.BASE_URL);
  await page.getByTestId("instance-add").click();
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "sqlite://:memory:",
  );
  await page.getByTestId("connection-type").click();
  await page.getByTitle("mysql", { exact: true }).click();
  await expect(page.getByTestId("connection-port")).toHaveValue("3306");
  await page.getByTestId("connection-type").click();
  await page.getByTitle("postgres", { exact: true }).click();
  await expect(page.getByTestId("connection-port")).toHaveValue("5432");
  await page
    .getByTestId("instance-dsn")
    .fill("postgresql://alice:p%40ss@[::1]:5433/app?sslmode=require&custom=1");
  await expect(page.getByTestId("connection-user")).toHaveValue("alice");
  await expect(page.getByTestId("connection-host")).toHaveValue("::1");
  await expect(page.getByTestId("connection-port")).toHaveValue("5433");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last.dsn).toContain("custom=1");
  expect(last.name).toMatch(/^postgresql-alice-5433-[a-f0-9]{3}$/);
  expect(last.id).toMatch(/^db-[a-f0-9]{12}$/);
  // Edit opens with the saved connection; the password stays blank.
  await page.getByRole("button", { name: /Edit/ }).click();
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "postgresql://alice@[::1]:5433/app?sslmode=require&custom=1",
  );
  await expect(page.getByTestId("connection-host")).toHaveValue("::1");
  await expect(page.getByTestId("connection-user")).toHaveValue("alice");
  await expect(page.getByTestId("connection-password")).toHaveValue("");
  await expect(page.getByTestId("connection-password")).toHaveAttribute(
    "placeholder",
    "Leave blank to keep the saved credentials",
  );
  await expect(page.getByTestId("connection-password")).toHaveAttribute(
    "autocomplete",
    "new-password",
  );
  await page.getByTestId("instance-name").fill("renamed");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last).toEqual({ name: "renamed", memo: "" });
  // A changed connection goes with keep_secrets, without a password.
  await page.getByRole("button", { name: /Edit/ }).click();
  await page.getByTestId("connection-port").fill("6432");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last.dsn).toBe(
    "postgresql://alice:@[::1]:6432/app?sslmode=require&custom=1",
  );
  expect(last.keep_secrets).toBe(true);
  await page.getByTestId("instance-add").click();
  await page.getByTestId("connection-type").click();
  await page.getByTitle("sqlite", { exact: true }).click();
  await expect(page.getByTestId("connection-host")).toHaveCount(0);
  await page
    .getByTestId("connection-storage")
    .getByText("File", { exact: true })
    .click();
  await expect(
    page.getByRole("radio", { name: "File", exact: true }),
  ).toBeChecked();
  await page.getByTestId("connection-path").fill("/data/app.db");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last.dsn).toBe("sqlite:///data/app.db");
  expect(last.name).toMatch(/^sqlite-app.db-/);
  await page.getByTestId("instance-add").click();
  await page.getByTestId("connection-type").click();
  await page.getByTitle("sqlite", { exact: true }).click();
  await page
    .getByTestId("connection-storage")
    .getByText("Memory", { exact: true })
    .click();
  await expect(
    page.getByRole("radio", { name: "Memory", exact: true }),
  ).toBeChecked();
  await expect(page.getByTestId("connection-path")).toHaveCount(0);
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last.dsn).toBe("sqlite://:memory:");
});
test("live DSN, options, draft tests and invalid edits", async ({ page }) => {
  let requests = 0;
  await page.route("**/api/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === "/api/connection/test") {
      requests++;
      return route.fulfill({ json: { ok: true } });
    }
    return route.fulfill({
      json:
        path === "/api/instances"
          ? { instances: [] }
          : path === "/api/tokens"
            ? { tokens: [] }
            : { default_instance: "" },
    });
  });
  await page.goto(process.env.BASE_URL);
  await page.getByTestId("instance-add").click();
  await expect(page.getByTestId("instance-dsn")).toHaveAttribute(
    "type",
    "text",
  );
  await page.getByTestId("connection-type").click();
  await page.getByTitle("mysql", { exact: true }).click();
  await page.getByTestId("connection-user").fill("alice");
  await page.getByTestId("connection-password").fill("p@ss");
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "mysql://alice:p%40ss@localhost:3306/",
  );
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "Connected",
  );
  expect(requests).toBe(1);
  await page.getByTestId("connection-port").fill("3307");
  await expect(page.getByTestId("connection-test-result")).toHaveCount(0);
  await expect(page.getByTestId("instance-dsn")).toHaveValue(/:3307\//);
  await page
    .getByTestId("instance-dsn")
    .fill(
      "postgres://bob:secret@localhost:5432/app?sslmode=require&custom=yes",
    );
  await expect(page.getByTestId("connection-user")).toHaveValue("bob");
  await page.getByText("Advanced parameters", { exact: true }).click();
  await page.getByRole("radio", { name: "verify-full", exact: true }).click();
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    /custom=yes&sslmode=verify-full/,
  );
  await page.getByTestId("instance-dsn").fill("postgres://");
  await expect(page.getByTestId("instance-save")).toBeDisabled();
  await expect(page.getByTestId("connection-test")).toBeDisabled();
  await expect(page.getByTestId("instance-dsn")).toHaveValue("postgres://");
});
test("real backend tests unsaved memory then retained saved connection", async ({
  page,
  request,
}) => {
  const base = process.env.BASE_URL;
  // The ADMIN_TOKEN the server was started with: the page keeps it as its
  // session, and so does a request that sends it as a bearer.
  const token = process.env.ADMIN_TOKEN;
  if (!token)
    throw new Error(
      "Set ADMIN_TOKEN to the ADMIN_TOKEN the server was started with.",
    );
  const headers = { Authorization: "Bearer " + token };
  const before = await (
    await request.get(base + "/api/instances", { headers })
  ).json();
  await page.addInitScript(
    ([key, value]) => localStorage.setItem(key, value),
    [TOKEN_KEY, token],
  );
  await page.goto(base);
  await page.getByTestId("instance-add").click();
  const id = "preview_" + Date.now();
  await page.getByTestId("instance-id").fill(id);
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "sqlite://:memory:",
  );
  await expect(page.getByTestId("connection-host")).toHaveCount(0);
  await expect(page.getByTestId("connection-path")).toHaveCount(0);
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "Connected",
  );
  const after = await (
    await request.get(base + "/api/instances", { headers })
  ).json();
  expect(after.instances.length).toBe(before.instances.length);
  await page.getByTestId("instance-save").click();
  const row = page.getByTestId("instance-row-" + id);
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: /Edit/ }).click();
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "sqlite://:memory:",
  );
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "Connected",
  );
  // A changed connection is tested as it would be saved.
  await page.getByTestId("instance-dsn").fill("sqlite://:memory:?cache=shared");
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "Connected",
  );
  await request.delete(base + "/api/instances/" + id, { headers });
});
test("real backend edits a saved connection without showing its secrets", async ({
  page,
  request,
}) => {
  const base = process.env.BASE_URL;
  const token = process.env.ADMIN_TOKEN;
  if (!token)
    throw new Error(
      "Set ADMIN_TOKEN to the ADMIN_TOKEN the server was started with.",
    );
  const headers = { Authorization: "Bearer " + token };
  const id = "edit_" + Date.now();
  const created = await request.post(base + "/api/instances", {
    headers,
    data: {
      id,
      name: "Edit me",
      dsn: "postgres://admin:SECRET-PW@127.0.0.1:1/app?sslmode=disable&sslpassword=SECRET-KEY",
    },
  });
  expect(created.status()).toBe(201);
  await page.addInitScript(
    ([key, value]) => localStorage.setItem(key, value),
    [TOKEN_KEY, token],
  );
  await page.goto(base);
  await page
    .getByTestId("instance-row-" + id)
    .getByRole("button", { name: /Edit/ })
    .click();
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "postgres://admin@127.0.0.1:1/app?sslmode=disable",
  );
  await expect(page.getByTestId("connection-host")).toHaveValue("127.0.0.1");
  await expect(page.getByTestId("connection-port")).toHaveValue("1");
  await expect(page.getByTestId("connection-user")).toHaveValue("admin");
  await expect(page.getByTestId("connection-database")).toHaveValue("app");
  await expect(page.getByTestId("connection-password")).toHaveValue("");
  const secrets = async () =>
    (await page.content()) +
    (await page
      .locator("input")
      .evaluateAll((all) => all.map((input) => input.value).join("\n")));
  expect(await secrets()).not.toMatch(/SECRET-PW|SECRET-KEY/);
  // The edit is tested with the saved secrets, which do not come back.
  await page.getByTestId("connection-port").fill("2");
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toBeVisible();
  expect(await secrets()).not.toMatch(/SECRET-PW|SECRET-KEY/);
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  // Saved with the new port, and still with its secrets.
  const after = await request.get(
    base + "/api/instances/" + id + "/connection",
    {
      headers,
    },
  );
  expect(await after.json()).toEqual({
    dsn: "postgres://admin@127.0.0.1:2/app?sslmode=disable",
    has_secret: true,
  });
  await request.delete(base + "/api/instances/" + id, { headers });
});
for (const action of [
  "Add and cancel",
  "navigate",
  "navigate before an error",
]) {
  test(`a delayed Edit is ignored after ${action}`, async ({ page }) => {
    const started = Promise.withResolvers();
    const release = Promise.withResolvers();
    await page.route("**/api/**", async (route) => {
      const path = new URL(route.request().url()).pathname;
      if (path.endsWith("/connection")) {
        started.resolve();
        await release.promise;
        return route.fulfill(
          action.endsWith("error")
            ? { status: 404, json: { error: "Stale edit error" } }
            : { json: { dsn: "sqlite://:memory:", has_secret: false } },
        );
      }
      await route.fulfill({
        json:
          path === "/api/instances"
            ? { instances: [{ id: "app", source: "managed" }] }
            : { tokens: [], default_instance: "" },
      });
    });
    await page.goto(process.env.BASE_URL);
    await page.getByTestId("instance-edit").click();
    await started.promise;
    if (action === "Add and cancel") {
      await page.getByTestId("instance-add").click();
      await page.getByRole("button", { name: "Close" }).click();
      await expect(page.getByRole("dialog")).toBeHidden();
    } else {
      await page.getByTestId("nav-tokens").click();
      await expect(page.getByTestId("token-add")).toBeVisible();
    }
    const response = page.waitForResponse((r) =>
      r.url().endsWith("/connection"),
    );
    release.resolve();
    await (await response).finished();
    // Give the response handler and React a chance to render a stale result.
    await page.evaluate(
      () =>
        new Promise((done) =>
          requestAnimationFrame(() => requestAnimationFrame(done)),
        ),
    );
    await expect(page.getByTestId("instance-id")).toHaveCount(0);
    await expect(page.getByText("Stale edit error")).toHaveCount(0);
  });
}
test("stale draft result is ignored and failure does not block saving", async ({
  page,
}) => {
  let release;
  let started = false;
  await page.route("**/api/**", async (route) => {
    const p = new URL(route.request().url()).pathname;
    if (p === "/api/connection/test") {
      started = true;
      await new Promise((r) => {
        release = r;
      });
      return route.fulfill({
        json: { ok: false, error: "Connection refused" },
      });
    }
    await route.fulfill({
      json:
        p === "/api/instances"
          ? { instances: [] }
          : p === "/api/tokens"
            ? { tokens: [] }
            : { default_instance: "" },
    });
  });
  await page.goto(process.env.BASE_URL);
  await page.getByTestId("instance-add").click();
  await page.getByTestId("connection-test").click();
  await expect.poll(() => started).toBe(true);
  await page.getByTestId("instance-dsn").fill("sqlite://:memory:?cache=shared");
  release();
  await page.waitForResponse((r) => r.url().endsWith("/api/connection/test"));
  await expect(page.getByTestId("connection-test-result")).toHaveCount(0);
  started = false;
  await page.getByTestId("connection-test").click();
  await expect.poll(() => started).toBe(true);
  release();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "Connection refused",
  );
  await expect(page.getByTestId("instance-save")).toBeEnabled();
});
