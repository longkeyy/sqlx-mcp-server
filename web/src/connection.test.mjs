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
