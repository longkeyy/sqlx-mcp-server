export const ports = {
  mysql: 3306,
  mariadb: 3306,
  percona: 3306,
  tidb: 4000,
  doris: 9030,
  oceanbase: 3306,
  starrocks: 9030,
  postgres: 5432,
  postgresql: 5432,
  cockroach: 26257,
  greenplum: 5432,
  opengauss: 5432,
  mogdb: 5432,
  sqlserver: 1433,
  clickhouse: 9000,
  sqlite: "",
};
export const blank = (type = "mysql") => ({
  type,
  host: "localhost",
  port: String(ports[type]),
  user: "",
  password: "",
  database: "",
  instance: "",
  params: "",
  sqliteMode: "file",
  path: "",
});
export function parseDSN(value) {
  if (value.includes("#")) throw Error("Encode # as %23 in the DSN");
  const type = value.split("://")[0];
  validateParams(
    value.includes("?") ? value.slice(value.indexOf("?") + 1) : "",
  );
  if (!Object.hasOwn(ports, type)) throw Error("Unsupported database type");
  if (type === "sqlite") {
    const raw = value.slice(9),
      i = raw.indexOf("?"),
      path = decodeURIComponent(i < 0 ? raw : raw.slice(0, i));
    return {
      ...blank(type),
      sqliteMode: path === ":memory:" ? "memory" : "file",
      path,
      params: i < 0 ? "" : raw.slice(i + 1),
    };
  }
  const u = new URL(value);
  const query = u.searchParams;
  let database;
  if (type === "sqlserver") {
    // SQL Server treats query keys case-insensitively. Remove the original
    // spelling so building the edited URL cannot add a second database key.
    const key = [...query.keys()].find((k) => k.toLowerCase() === "database");
    database = key ? query.get(key) : "";
    if (key) query.delete(key);
  } else {
    database = decodeURIComponent(u.pathname.slice(1));
  }
  return {
    ...blank(type),
    host: u.hostname.replace(/^\[|\]$/g, ""),
    port: u.port || String(ports[type]),
    user: decodeURIComponent(u.username),
    password: decodeURIComponent(u.password),
    database,
    instance:
      type === "sqlserver" ? decodeURIComponent(u.pathname.slice(1)) : "",
    params: type === "sqlserver" ? query.toString() : u.search.slice(1),
  };
}
export function buildDSN(c) {
  if (!Object.hasOwn(ports, c.type)) throw Error("Unsupported database type");
  validateParams(c.params);
  if (c.params.includes("#")) throw Error("Encode # as %23 in parameters");
  if (c.type === "sqlite") {
    if (c.sqliteMode === "file" && !c.path.trim())
      throw Error("Enter a SQLite file path");
    return (
      "sqlite://" +
      (c.sqliteMode === "memory"
        ? ":memory:"
        : c.path.split("/").map(encodeURIComponent).join("/")) +
      (c.params ? "?" + c.params : "")
    );
  }
  if (!c.host.trim()) throw Error("Enter a host");
  if (!/^\d+$/.test(c.port) || +c.port < 1 || +c.port > 65535)
    throw Error("Port must be 1–65535");
  const host = c.host.includes(":")
    ? "[" + c.host.replace(/^\[|\]$/g, "") + "]"
    : c.host;
  let params = c.params;
  if (c.type === "sqlserver") {
    const q = new URLSearchParams(params);
    q.set("database", c.database);
    params = q.toString();
  }
  return (
    c.type +
    "://" +
    (c.user || c.password
      ? encodeURIComponent(c.user) + ":" + encodeURIComponent(c.password) + "@"
      : "") +
    host +
    ":" +
    c.port +
    "/" +
    encodeURIComponent(c.type === "sqlserver" ? c.instance : c.database) +
    (params ? "?" + params : "")
  );
}
export function suggestedName(c, suffix) {
  return c.type === "sqlite"
    ? "sqlite-" +
        (c.sqliteMode === "memory"
          ? "memory"
          : c.path.split("/").filter(Boolean).pop() || "file") +
        "-" +
        suffix
    : [c.type, c.user || "anonymous", c.port, suffix].join("-");
}
export function newInstance() {
  return {
    kind: "instance",
    id: "db-" + crypto.randomUUID().replaceAll("-", "").slice(0, 12),
    name: "",
    memo: "",
    dsn: "sqlite://:memory:",
    connection: { ...blank("sqlite"), sqliteMode: "memory" },
    suffix: crypto.randomUUID().replaceAll("-", "").slice(0, 3),
  };
}
// editForm is the Edit dialog of a saved instance. stored is what the
// connection route returned: the saved DSN without its secrets (dsn) and
// whether it has any (has_secret); or, when the server cannot show the
// connection at all, the reason (hidden), which leaves only the name and the
// notes to edit. A DSN the form cannot read is kept as it is, with the reason
// in parseError and no connection fields.
export function editForm(instance, stored) {
  const form = {
    kind: "instance",
    edit: true,
    id: instance.id,
    name: instance.name ?? "",
    memo: instance.memo ?? "",
    dsn: stored.dsn ?? "",
    baseline: stored.dsn ?? "",
    hasSecret: !!stored.has_secret,
    hidden: stored.hidden ?? "",
    connection: null,
    parseError: "",
  };
  if (form.hidden) return form;
  try {
    const connection = parseDSN(form.dsn);
    buildDSN(connection);
    return { ...form, connection };
  } catch (e) {
    return { ...form, parseError: e.message };
  }
}
// isDirty tells whether the connection of an Edit dialog differs from the one
// it opened with. Only then is it sent, and with keep_secrets, so that the
// secrets it leaves out keep their saved values.
export function isDirty(form) {
  return !!form.edit && form.dsn !== form.baseline;
}
// defaultName is the name an instance gets when its name is left blank.
export function defaultName(form) {
  return form.connection
    ? suggestedName(form.connection, form.suffix || "db")
    : form.id || "";
}
// checkedDSN returns the DSN of the form, or throws why it cannot be sent.
function checkedDSN(form) {
  if (form.parseError || !form.dsn)
    throw Error(form.parseError || "Enter a valid connection string");
  parseDSN(form.dsn);
  return form.dsn;
}
// saveRequest is the API call that saves an instance dialog: a new instance
// with its connection, an edit with its connection only when it changed.
export function saveRequest(form) {
  const name = form.name.trim() || defaultName(form);
  if (!form.edit)
    return {
      path: "/instances",
      method: "POST",
      body: { id: form.id, name, memo: form.memo, dsn: checkedDSN(form) },
    };
  const body = { name, memo: form.memo };
  if (isDirty(form)) {
    body.dsn = checkedDSN(form);
    body.keep_secrets = true;
  }
  return {
    path: "/instances/" + encodeURIComponent(form.id),
    method: "PATCH",
    body,
  };
}
// testRequest is the API call that tests the connection of an instance dialog:
// the saved instance while an edit has not changed it, else the connection as
// it would be saved, which the server completes with the saved secrets.
export function testRequest(form) {
  if (form.edit && !isDirty(form))
    return { path: "/instances/" + encodeURIComponent(form.id) + "/test" };
  return {
    path: form.edit
      ? "/instances/" + encodeURIComponent(form.id) + "/connection/test"
      : "/connection/test",
    body: { dsn: checkedDSN(form) },
  };
}
export const labels = {
  mysql: "MySQL",
  mariadb: "MariaDB",
  percona: "Percona",
  tidb: "TiDB",
  doris: "Apache Doris",
  oceanbase: "OceanBase",
  starrocks: "StarRocks",
  postgres: "PostgreSQL",
  postgresql: "PostgreSQL",
  cockroach: "CockroachDB",
  greenplum: "Greenplum",
  opengauss: "openGauss",
  mogdb: "MogDB",
  sqlserver: "SQL Server",
  clickhouse: "ClickHouse",
  sqlite: "SQLite",
};
export function suggestions(type) {
  if (type === "sqlite") return { user: "", database: "" };
  if (["postgres", "postgresql"].includes(type))
    return { user: "postgres", database: "postgres" };
  if (type === "cockroach") return { user: "root", database: "defaultdb" };
  if (type === "sqlserver") return { user: "sa", database: "master" };
  if (type === "clickhouse") return { user: "default", database: "default" };
  return {
    user: ["mysql", "mariadb", "percona"].includes(type) ? "root" : "",
    database: "",
  };
}
export function switchType(c, type) {
  const prev = suggestions(c.type),
    next = suggestions(type);
  const query = new URLSearchParams(c.params);
  const nextKeys = optionsFor(type);
  for (const key of Object.keys(optionsFor(c.type)))
    if (!Object.hasOwn(nextKeys, key)) query.delete(key);
  return {
    ...c,
    type,
    port: String(ports[type]),
    params: query.toString(),
    user: !c.user || c.user === prev.user ? next.user : c.user,
    database:
      !c.database || c.database === prev.database ? next.database : c.database,
  };
}
export function withParam(params, key, value) {
  const query = new URLSearchParams(params);
  query.delete(key);
  if (value !== "") query.set(key, value);
  return query.toString();
}
export function optionsFor(type) {
  if (type === "sqlite")
    return {
      mode: ["ro", "rw", "rwc", "memory"],
      cache: ["shared", "private"],
    };
  if (type === "sqlserver") return { encrypt: ["true", "false", "strict"] };
  if (type === "clickhouse") return { secure: ["true", "false"] };
  if (
    [
      "mysql",
      "mariadb",
      "percona",
      "tidb",
      "doris",
      "oceanbase",
      "starrocks",
    ].includes(type)
  )
    return {
      charset: ["utf8mb4", "utf8", "latin1"],
      tls: ["true", "false", "skip-verify", "preferred"],
    };
  return {
    sslmode: [
      "disable",
      "allow",
      "prefer",
      "require",
      "verify-ca",
      "verify-full",
    ],
  };
}
export function validateParams(params) {
  if (/[\s,#]/.test(params))
    throw Error("Separate parameters with &; URL-encode spaces, commas and #");
  if (/%(?![\da-f]{2})/i.test(params)) throw Error("Invalid percent encoding");
  const known = new Set([
    "sslmode",
    "mode",
    "cache",
    "charset",
    "tls",
    "encrypt",
    "secure",
    "database",
  ]);
  const seen = new Set();
  for (const [key] of new URLSearchParams(params)) {
    const normalized = key.toLowerCase();
    if (known.has(normalized) && seen.has(normalized))
      throw Error(`Parameter ${key} must appear only once`);
    seen.add(normalized);
  }
  for (const pair of params.split("&").filter(Boolean)) {
    if (!pair.includes("=")) throw Error("Parameters must use key=value");
  }
}
export function liveConnection(connection) {
  try {
    return { connection, dsn: buildDSN(connection), parseError: "" };
  } catch (e) {
    return { connection, dsn: "", parseError: e.message };
  }
}
export function optionHint(key, value) {
  if (!value) return "Omitted; uses driver defaults";
  const hints = {
    sslmode: {
      disable: "TLS disabled",
      allow: "Prefer plaintext; try TLS if required",
      prefer: "Prefer TLS; plaintext fallback allowed",
      require: "Require encryption; hostname not checked",
      "verify-ca": "Encrypt and verify certificate authority",
      "verify-full": "Encrypt and verify certificate and hostname",
    },
    tls: {
      true: "Enable TLS and verify certificate",
      false: "TLS disabled",
      "skip-verify": "TLS without certificate verification",
      preferred: "Prefer TLS; plaintext fallback allowed",
    },
    mode: {
      ro: "Open existing file read only",
      rw: "Open existing file read/write",
      rwc: "Read/write; create if missing",
      memory: "In-memory; lost when closed",
    },
    cache: { shared: "Shared cache", private: "Private cache" },
    encrypt: {
      true: "Require encryption",
      false: "Encryption not required",
      strict: "Strict encryption; server support required",
    },
    secure: { true: "Enable TLS", false: "TLS disabled" },
  };
  return hints[key]?.[value] || "Pass the selected value to the driver";
}
