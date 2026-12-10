import { test, expect } from "@playwright/test";
import { TOKEN_KEY } from "../src/adminApi.mjs";

const initialize = {
  jsonrpc: "2.0",
  id: 1,
  method: "initialize",
  params: {
    protocolVersion: "2025-03-26",
    capabilities: {},
    clientInfo: { name: "ui-test", version: "0" },
  },
};
const mcpHeaders = {
  Accept: "application/json, text/event-stream",
  "Content-Type": "application/json",
};

// Creating a token shows the addresses that carry it, for every instance the
// API lists, as text and on the clipboard. Only /api is mocked; the page comes
// from the real server at BASE_URL.
test("a new token comes with ready-to-paste MCP addresses", async ({
  page,
  context,
}) => {
  const secret = "sqlmcp_" + "0a".repeat(32);
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.route("**/api/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url());
    let data = {},
      status = 200;
    if (u.pathname === "/api/instances")
      data = {
        instances: ["app", "reporting"].map((id) => ({
          id,
          name: id,
          memo: "",
          source: "managed",
        })),
      };
    else if (u.pathname === "/api/tokens" && r.method() === "POST") {
      status = 201;
      data = {
        id: "t1",
        name: r.postDataJSON().name,
        allow_execute: false,
        created_at: "2026-12-10T00:00:00Z",
        token: secret,
      };
    } else if (u.pathname === "/api/tokens") data = { tokens: [] };
    else if (u.pathname === "/api/settings") data = { default_instance: "" };
    await route.fulfill({ status, json: data });
  });
  const origin = new URL(process.env.BASE_URL).origin;
  const t = (id) => page.getByTestId(id);

  await page.goto(process.env.BASE_URL);
  await t("nav-tokens").click();
  await t("token-add").click();
  await t("token-name").fill("agent");
  await t("token-save").click();
  await expect(t("token-secret")).toHaveText(secret);

  const base = `${origin}/t/${secret}`;
  const url = (row) => t(row).getByTestId("token-address-url");
  await expect(url("token-address-gateway")).toHaveText(`${base}/mcp`);
  await expect(url("token-address-db-app")).toHaveText(`${base}/db/app/mcp`);
  await expect(url("token-address-db-reporting")).toHaveText(
    `${base}/db/reporting/mcp`,
  );
  expect(JSON.parse(await t("token-client-config").innerText())).toEqual({
    mcpServers: {
      "sql-app": { type: "http", url: `${base}/db/app/mcp` },
      "sql-reporting": { type: "http", url: `${base}/db/reporting/mcp` },
    },
  });

  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await t("token-secret").locator("xpath=..").locator(".ant-typography-copy").click();
  await expect.poll(clipboard).toBe(secret);
  await t("token-address-db-app").locator(".ant-typography-copy").click();
  await expect.poll(clipboard).toBe(`${base}/db/app/mcp`);

  await t("token-addresses-sse").click();
  await expect(url("token-address-gateway")).toHaveText(`${base}/sse`);
  await expect(url("token-address-db-app")).toHaveText(`${base}/db/app/sse`);
  expect(
    JSON.parse(await t("token-client-config").innerText()).mcpServers["sql-app"],
  ).toEqual({ type: "sse", url: `${base}/db/app/sse` });
  await t("token-client-config-copy").locator(".ant-typography-copy").click();
  await expect
    .poll(async () => JSON.parse(await clipboard()).mcpServers["sql-reporting"])
    .toEqual({ type: "sse", url: `${base}/db/reporting/sse` });
});

// Against the real server: the address shown for a new token answers MCP
// until the token is revoked. The gateway address needs no instance.
test("real backend serves a shown address until the token is revoked", async ({
  page,
  request,
}) => {
  const base = process.env.BASE_URL;
  // The server's admin token: ADMIN_TOKEN, or the content of
  // <data-dir>/admin-token.
  const token = process.env.ADMIN_TOKEN;
  if (!token)
    throw new Error(
      "Set ADMIN_TOKEN to the server's admin token (ADMIN_TOKEN, or <data-dir>/admin-token).",
    );
  await page.addInitScript(
    ([key, value]) => localStorage.setItem(key, value),
    [TOKEN_KEY, token],
  );
  const t = (id) => page.getByTestId(id);
  const name = "addresses_" + Date.now();

  await page.goto(base);
  await t("nav-tokens").click();
  await t("token-add").click();
  await t("token-name").fill(name);
  await t("token-save").click();
  const secret = (await t("token-secret").innerText()).trim();
  const gateway = await t("token-address-gateway")
    .getByTestId("token-address-url")
    .innerText();
  expect(gateway).toBe(`${new URL(base).origin}/t/${secret}/mcp`);

  const answer = await request.post(gateway, {
    headers: mcpHeaders,
    data: initialize,
  });
  expect(answer.status()).toBe(200);
  expect(await answer.text()).toContain("serverInfo");

  await t("token-row-" + name).getByTestId("token-revoke").click();
  await t("confirm-delete").click();
  await expect(t("token-row-" + name)).toHaveCount(0);
  const refused = await request.post(gateway, {
    headers: mcpHeaders,
    data: initialize,
  });
  expect(refused.status()).toBe(401);
});
