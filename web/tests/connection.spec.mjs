import { test, expect } from "@playwright/test";
test("structured connection defaults, paste, generated identity and editing", async ({
  page,
}) => {
  const records = [];
  let last;
  await page.route("**/api/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url());
    let data = {};
    if (u.pathname === "/api/instances" && r.method() === "GET")
      data = { instances: records };
    else if (u.pathname === "/api/tokens") data = { tokens: [] };
    else if (u.pathname === "/api/settings") data = { default_instance: "" };
    else if (r.method() === "POST") {
      last = r.postDataJSON();
      records.push({
        id: last.id,
        name: last.name,
        memo: "",
        source: "managed",
      });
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
  await page.getByRole("button", { name: /编.*辑/ }).click();
  await expect(page.getByTestId("instance-dsn")).toHaveCount(0);
  await page.getByTestId("instance-name").fill("renamed");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last).not.toHaveProperty("dsn");
  await page.getByTestId("instance-add").click();
  await page.getByTestId("connection-type").click();
  await page.getByTitle("sqlite", { exact: true }).click();
  await expect(page.getByTestId("connection-host")).toHaveCount(0);
  await page.getByTestId("connection-path").fill("/data/app.db");
  await page.getByTestId("instance-save").click();
  await expect(page.getByTestId("instance-save")).toBeHidden();
  expect(last.dsn).toBe("sqlite:///data/app.db");
  expect(last.name).toMatch(/^sqlite-app.db-/);
  await page.getByTestId("instance-add").click();
  await page.getByTestId("connection-type").click();
  await page.getByTitle("sqlite", { exact: true }).click();
  await page.getByTestId("connection-storage").click();
  await page.getByTitle("内存（关闭连接后丢失）", { exact: true }).click();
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
  await page.getByTestId("connection-user").fill("alice");
  await page.getByTestId("connection-password").fill("p@ss");
  await expect(page.getByTestId("instance-dsn")).toHaveValue(
    "mysql://alice:p%40ss@localhost:3306/",
  );
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "连接成功",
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
  await page.getByText("高级连接参数", { exact: true }).click();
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
  const before = await (await request.get(base + "/api/instances")).json();
  await page.goto(base);
  await page.getByTestId("instance-add").click();
  const id = "preview_" + Date.now();
  await page.getByTestId("instance-id").fill(id);
  await page.getByTestId("instance-dsn").fill("sqlite://:memory:");
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "连接成功",
  );
  const after = await (await request.get(base + "/api/instances")).json();
  expect(after.instances.length).toBe(before.instances.length);
  await page.getByTestId("instance-save").click();
  const row = page.getByTestId("instance-row-" + id);
  await expect(row).toBeVisible();
  await row.getByRole("button", { name: /编.*辑/ }).click();
  await expect(page.getByTestId("instance-dsn")).toHaveCount(0);
  await page.getByTestId("connection-test").click();
  await expect(page.getByTestId("connection-test-result")).toContainText(
    "连接成功",
  );
  await request.delete(base + "/api/instances/" + id);
});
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
  await page.getByTestId("connection-port").fill("3308");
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
