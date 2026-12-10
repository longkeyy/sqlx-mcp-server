// Addresses that carry an MCP token in the URL path, for clients that take
// only an address: /t/<token>/mcp reaches the gateway and
// /t/<token>/db/<id>/mcp one instance. Legacy SSE clients use /sse instead of
// /mcp; the server announces their message endpoint under the same prefix.

// The client config "type" for each transport.
const configTypes = { mcp: "http", sse: "sse" };

// mcpAddresses returns the gateway address and one address per instance id,
// in the given order. origin is where the browser reached the server, such as
// location.origin, so the addresses also work behind a reverse proxy. The
// token and ids are percent-encoded as path segments.
export function mcpAddresses(origin, token, ids, transport = "mcp") {
  const root = String(origin ?? "").replace(/\/+$/, "");
  if (root === "") throw new Error("an origin is required");
  if (!token) throw new Error("a token is required");
  if (!Object.hasOwn(configTypes, transport)) {
    throw new Error(`unknown transport ${JSON.stringify(transport)}`);
  }
  const base = `${root}/t/${encodeURIComponent(token)}`;
  return {
    transport,
    gateway: `${base}/${transport}`,
    instances: ids.map((id) => {
      if (!id) throw new Error("an instance id is required");
      return { id, url: `${base}/db/${encodeURIComponent(id)}/${transport}` };
    }),
  };
}

// clientConfig returns the mcpServers JSON that most clients accept: one
// server per instance, named sql-<id>, so each one describes its own database
// and dialect, or the gateway, named sql, when there is no instance yet.
export function clientConfig({ transport, gateway, instances }) {
  const type = Object.hasOwn(configTypes, transport) && configTypes[transport];
  if (!type) throw new Error(`unknown transport ${JSON.stringify(transport)}`);
  const servers = {};
  if (instances.length === 0) servers.sql = { type, url: gateway };
  for (const { id, url } of instances) servers[`sql-${id}`] = { type, url };
  return JSON.stringify({ mcpServers: servers }, null, 2);
}
