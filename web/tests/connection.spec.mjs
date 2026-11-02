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
