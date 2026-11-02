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
    dsn: "",
    connection: blank(),
    suffix: crypto.randomUUID().replaceAll("-", "").slice(0, 3),
    replace: true,
  };
}
