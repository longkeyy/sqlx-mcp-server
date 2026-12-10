import test from "node:test";
import assert from "node:assert/strict";
import { clientConfig, mcpAddresses } from "./mcpUrls.mjs";

const origin = "http://127.0.0.1:8088";

test("addresses carry the token in the path", () => {
  assert.deepEqual(mcpAddresses(origin, "sqlmcp_abc", ["app", "reporting"]), {
    transport: "mcp",
    gateway: "http://127.0.0.1:8088/t/sqlmcp_abc/mcp",
    instances: [
      { id: "app", url: "http://127.0.0.1:8088/t/sqlmcp_abc/db/app/mcp" },
      {
        id: "reporting",
        url: "http://127.0.0.1:8088/t/sqlmcp_abc/db/reporting/mcp",
      },
    ],
  });
});

test("sse addresses serve legacy clients", () => {
  assert.deepEqual(mcpAddresses(origin, "sqlmcp_abc", ["app"], "sse"), {
    transport: "sse",
    gateway: "http://127.0.0.1:8088/t/sqlmcp_abc/sse",
    instances: [
      { id: "app", url: "http://127.0.0.1:8088/t/sqlmcp_abc/db/app/sse" },
    ],
  });
});

test("the origin may end with slashes", () => {
  const { gateway } = mcpAddresses("https://sql.example.com:8443//", "t1", []);
  assert.equal(gateway, "https://sql.example.com:8443/t/t1/mcp");
});

test("token and instance ids are escaped as path segments", () => {
  // The server percent-decodes the segment; the Go side tests this exact
  // encoding of the same legacy token.
  const { gateway, instances } = mcpAddresses(
    origin,
    "le/ga cy+%?#;token",
    ["a/b c"],
  );
  assert.equal(
    gateway,
    "http://127.0.0.1:8088/t/le%2Fga%20cy%2B%25%3F%23%3Btoken/mcp",
  );
  assert.equal(
    instances[0].url,
    "http://127.0.0.1:8088/t/le%2Fga%20cy%2B%25%3F%23%3Btoken/db/a%2Fb%20c/mcp",
  );
});

test("bad input is refused", () => {
  assert.throws(() => mcpAddresses(origin, "", []), /token/);
  assert.throws(() => mcpAddresses("", "t1", []), /origin/);
  assert.throws(() => mcpAddresses(origin, "t1", [], "ws"), /transport/);
  assert.throws(() => mcpAddresses(origin, "t1", [""]), /instance/);
});

test("client config names one server per instance", () => {
  const addresses = mcpAddresses(origin, "t1", ["app", "reporting"]);
  assert.deepEqual(JSON.parse(clientConfig(addresses)), {
    mcpServers: {
      "sql-app": { type: "http", url: "http://127.0.0.1:8088/t/t1/db/app/mcp" },
      "sql-reporting": {
        type: "http",
        url: "http://127.0.0.1:8088/t/t1/db/reporting/mcp",
      },
    },
  });
});

test("client config for sse clients says so", () => {
  const addresses = mcpAddresses(origin, "t1", ["app"], "sse");
  assert.deepEqual(JSON.parse(clientConfig(addresses)).mcpServers, {
    "sql-app": { type: "sse", url: "http://127.0.0.1:8088/t/t1/db/app/sse" },
  });
});

test("client config falls back to the gateway without instances", () => {
  const config = clientConfig(mcpAddresses(origin, "t1", []));
  assert.deepEqual(JSON.parse(config), {
    mcpServers: { sql: { type: "http", url: "http://127.0.0.1:8088/t/t1/mcp" } },
  });
  assert.match(config, /^\{\n  "mcpServers"/, "indented for pasting");
});

test("client config refuses an unknown transport", () => {
  const addresses = { ...mcpAddresses(origin, "t1", []), transport: "ws" };
  assert.throws(() => clientConfig(addresses), /transport/);
});
