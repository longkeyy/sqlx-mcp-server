import test from "node:test";
import assert from "node:assert/strict";
import {
  blank,
  parseDSN,
  buildDSN,
  suggestedName,
  ports,
} from "./connection.mjs";
test("all aliases preserve credentials IPv6 query options", () => {
  for (const type of Object.keys(ports).filter((x) => x !== "sqlite")) {
    const c = {
      ...blank(type),
      host: "::1",
      user: "a@b",
      password: "p:/?#%",
      database: "a/b",
      params: "sslmode=require&x=1&x=2",
    };
    const parsed = parseDSN(buildDSN(c));
    assert.deepEqual(parsed, c);
  }
});
test("sqlite paths memory and escaping", () => {
  for (const path of ["/data/a b.db", "relative.db", "/data/a?#%.db"]) {
    const c = { ...blank("sqlite"), path, params: "cache=shared" };
    assert.deepEqual(parseDSN(buildDSN(c)), c);
  }
  assert.equal(
    buildDSN({ ...blank("sqlite"), sqliteMode: "memory" }),
    "sqlite://:memory:",
  );
  assert.equal(parseDSN("sqlite://:memory:").sqliteMode, "memory");
});
test("names default ports invalid values", () => {
  assert.equal(parseDSN("postgresql://user@localhost/app").port, "5432");
  assert.equal(
    suggestedName({ ...blank("mysql"), user: "alice" }, "a1b"),
    "mysql-alice-3306-a1b",
  );
  assert.throws(() => buildDSN({ ...blank(), port: "70000" }));
  assert.throws(() => parseDSN("bad://host"));
});
test("reject fragment and prototype names", () => {
  assert.throws(() => parseDSN("postgres://localhost/db#x"));
  assert.throws(() => parseDSN("sqlite:///a#b"));
  assert.throws(() => parseDSN("toString://host"));
  assert.throws(() => buildDSN({ ...blank(), params: "x=#bad" }));
});
test("SQL Server query database and named instance", () => {
  const c = parseDSN(
    "sqlserver://sa:secret@host:1433/SQLExpress?database=app&encrypt=true",
  );
  assert.equal(c.database, "app");
  assert.equal(c.instance, "SQLExpress");
  assert.equal(
    buildDSN(c),
    "sqlserver://sa:secret@host:1433/SQLExpress?encrypt=true&database=app",
  );
});
import {
  switchType,
  withParam,
  liveConnection,
  suggestions,
} from "./connection.mjs";
test("suggestions preserve customized fields and never fill passwords", () => {
  let c = { ...blank(), ...suggestions("mysql") };
  c = switchType(c, "postgres");
  assert.equal(c.user, "postgres");
  assert.equal(c.database, "postgres");
  assert.equal(c.password, "");
  c = { ...c, user: "custom", database: "business", password: "secret" };
  assert.deepEqual(
    { ...switchType(c, "sqlserver"), type: c.type, port: c.port },
    c,
  );
});
test("known options replace duplicates, unknown parameters preserved", () => {
  assert.equal(
    withParam(
      "x=1&sslmode=allow&sslmode=require&x=2",
      "sslmode",
      "verify-full",
    ),
    "x=1&x=2&sslmode=verify-full",
  );
  assert.equal(withParam("x=1&sslmode=require", "sslmode", ""), "x=1");
});
test("live generation reports partial invalid fields instead of stale DSN", () => {
  const c = { ...blank(), user: "a", password: "@" };
  assert.match(liveConnection(c).dsn, /a:%40@/);
  assert.equal(liveConnection({ ...c, port: "" }).dsn, "");
  assert.ok(liveConnection({ ...c, port: "" }).parseError);
  assert.throws(() =>
    buildDSN({ ...c, params: "sslmode=require cache=shared" }),
  );
});
test("type switch removes incompatible known params preserving extras", () => {
  const c = { ...blank("postgres"), params: "sslmode=require&custom=yes" };
  assert.equal(switchType(c, "mysql").params, "custom=yes");
  assert.equal(
    switchType(c, "postgresql").params,
    "sslmode=require&custom=yes",
  );
  assert.throws(() =>
    parseDSN("postgres://host/db?sslmode=allow&sslmode=require"),
  );
});
