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
  if (value.includes("#")) throw Error("DSN 中的 # 必须编码为 %23");
  const type = value.split("://")[0];
  validateParams(
    value.includes("?") ? value.slice(value.indexOf("?") + 1) : "",
  );
  if (!Object.hasOwn(ports, type)) throw Error("不支持的数据库类型");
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
  const query = new URLSearchParams(u.search);
  const database =
    type === "sqlserver"
      ? query.get("database") || ""
      : decodeURIComponent(u.pathname.slice(1));
  if (type === "sqlserver") query.delete("database");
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
  if (!Object.hasOwn(ports, c.type)) throw Error("不支持的数据库类型");
  validateParams(c.params);
  if (c.params.includes("#")) throw Error("参数中的 # 必须编码为 %23");
  if (c.type === "sqlite") {
    if (c.sqliteMode === "file" && !c.path.trim())
      throw Error("请输入 SQLite 文件路径");
    return (
      "sqlite://" +
      (c.sqliteMode === "memory"
        ? ":memory:"
        : c.path.split("/").map(encodeURIComponent).join("/")) +
      (c.params ? "?" + c.params : "")
    );
  }
  if (!c.host.trim()) throw Error("请输入主机");
  if (!/^\d+$/.test(c.port) || +c.port < 1 || +c.port > 65535)
    throw Error("端口必须为 1–65535");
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
    dsn: buildDSN({ ...blank(), ...suggestions("mysql") }),
    connection: { ...blank(), ...suggestions("mysql") },
    suffix: crypto.randomUUID().replaceAll("-", "").slice(0, 3),
    replace: true,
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
    throw Error("参数请用 & 分隔，空格、逗号和 # 等字符须百分号编码");
  if (/%(?![\da-f]{2})/i.test(params)) throw Error("无效的百分号编码");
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
      throw Error(`参数 ${key} 只能填写一次`);
    seen.add(normalized);
  }
  for (const pair of params.split("&").filter(Boolean)) {
    if (!pair.includes("=")) throw Error("参数须为 key=value");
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
  if (!value) return "不传此参数，使用驱动默认行为";
  const hints = {
    sslmode: {
      disable: "不启用 TLS",
      allow: "优先不加密，按服务端要求尝试 TLS",
      prefer: "优先 TLS，失败可回退不加密",
      require: "要求加密；不校验主机名，证书校验依驱动配置",
      "verify-ca": "加密并校验证书签发链",
      "verify-full": "加密并校验证书与主机名",
    },
    tls: {
      true: "启用 TLS 并校验证书",
      false: "不启用 TLS",
      "skip-verify": "启用 TLS 但不校验证书",
      preferred: "优先 TLS，允许回退不加密",
    },
    mode: {
      ro: "只读打开已有文件",
      rw: "读写打开已有文件",
      rwc: "读写打开，允许创建文件",
      memory: "使用内存数据库，关闭后丢失",
    },
    cache: { shared: "连接间共享缓存", private: "连接使用独立缓存" },
    encrypt: {
      true: "要求加密",
      false: "不要求全程加密",
      strict: "严格加密模式，需服务端支持",
    },
    secure: { true: "启用 TLS", false: "不启用 TLS" },
  };
  return hints[key]?.[value] || "按所选值传递给数据库驱动";
}
