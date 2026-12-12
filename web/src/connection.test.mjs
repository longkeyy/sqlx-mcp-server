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
import {
  editForm,
  isDirty,
  saveRequest,
  testRequest,
  defaultName,
  newInstance,
} from "./connection.mjs";
const saved = { id: "app", name: "App", memo: "main", source: "managed" };
test("Edit opens with the saved connection and a blank password", () => {
  const form = editForm(saved, {
    dsn: "postgres://admin@db.example:5433/app?sslmode=require",
    has_secret: true,
  });
  assert.equal(form.kind, "instance");
  assert.equal(form.edit, true);
  assert.equal(form.id, "app");
  assert.equal(form.name, "App");
  assert.equal(form.memo, "main");
  assert.equal(
    form.dsn,
    "postgres://admin@db.example:5433/app?sslmode=require",
  );
  assert.equal(form.hasSecret, true);
  assert.equal(form.parseError, "");
  assert.deepEqual(form.connection, {
    ...blank("postgres"),
    host: "db.example",
    port: "5433",
    user: "admin",
    database: "app",
    params: "sslmode=require",
  });
  assert.equal(isDirty(form), false);
  const file = editForm(saved, {
    dsn: "sqlite:///data/app.db",
    has_secret: false,
  });
  assert.equal(file.hasSecret, false);
  assert.equal(file.connection.path, "/data/app.db");
});
test("Edit keeps SQL Server's database across a port change regardless of key case", () => {
  const form = editForm(saved, {
    dsn: "sqlserver://alice@db:1433/Reports?DataBase=sales+db&encrypt=true",
    has_secret: true,
  });
  assert.equal(form.connection.database, "sales db");
  assert.equal(form.connection.params, "encrypt=true");
  const port = {
    ...form,
    ...liveConnection({ ...form.connection, port: "1434" }),
  };
  const query = new URL(saveRequest(port).body.dsn).searchParams;
  assert.deepEqual(
    [...query],
    [
      ["encrypt", "true"],
      ["database", "sales db"],
    ],
  );
});
test("Edit keeps a saved connection the form cannot read as it is", () => {
  const dsn = "postgres://admin@db/app?sslmode=allow&sslmode=require";
  const form = editForm(saved, { dsn, has_secret: true });
  assert.equal(form.dsn, dsn);
  assert.equal(form.connection, null);
  assert.match(form.parseError, /only once/);
  assert.equal(isDirty(form), false);
  // Name and notes are still saved, without the connection.
  assert.deepEqual(saveRequest({ ...form, name: "Renamed" }), {
    path: "/instances/app",
    method: "PATCH",
    body: { name: "Renamed", memo: "main" },
  });
  assert.deepEqual(testRequest(form), { path: "/instances/app/test" });
});
test("Edit of a connection the server cannot show changes only name and notes", () => {
  const form = editForm(saved, { hidden: "cannot be shown" });
  assert.equal(form.hidden, "cannot be shown");
  assert.equal(form.dsn, "");
  assert.equal(form.connection, null);
  assert.equal(isDirty(form), false);
  assert.deepEqual(saveRequest({ ...form, memo: "new" }), {
    path: "/instances/app",
    method: "PATCH",
    body: { name: "App", memo: "new" },
  });
  assert.deepEqual(testRequest(form), { path: "/instances/app/test" });
});
test("a changed connection is saved with keep_secrets, an unchanged one not at all", () => {
  const form = editForm(saved, {
    dsn: "postgres://admin@db.example:5433/app",
    has_secret: true,
  });
  assert.deepEqual(saveRequest({ ...form, memo: "new" }), {
    path: "/instances/app",
    method: "PATCH",
    body: { name: "App", memo: "new" },
  });
  const port = {
    ...form,
    ...liveConnection({ ...form.connection, port: "6432" }),
  };
  assert.equal(isDirty(port), true);
  assert.deepEqual(saveRequest(port), {
    path: "/instances/app",
    method: "PATCH",
    body: {
      name: "App",
      memo: "main",
      dsn: "postgres://admin:@db.example:6432/app",
      keep_secrets: true,
    },
  });
  const typed = {
    ...form,
    ...liveConnection({ ...form.connection, password: "n3w" }),
  };
  assert.equal(
    saveRequest(typed).body.dsn,
    "postgres://admin:n3w@db.example:5433/app",
  );
  assert.equal(saveRequest(typed).body.keep_secrets, true);
  // Typed back to what was saved, it is unchanged again.
  assert.equal(isDirty({ ...port, dsn: form.dsn }), false);
  assert.throws(
    () => saveRequest({ ...port, parseError: "Enter a host" }),
    /Enter a host/,
  );
  assert.throws(
    () => saveRequest({ ...port, dsn: "" }),
    /Enter a valid connection string/,
  );
});
test("a blank name falls back to one made from the connection", () => {
  const form = editForm(
    { ...saved, name: "" },
    { dsn: "postgres://admin@db:5433/app", has_secret: false },
  );
  assert.equal(defaultName(form), "postgres-admin-5433-db");
  assert.equal(saveRequest(form).body.name, "postgres-admin-5433-db");
  const hidden = editForm(
    { ...saved, name: " " },
    { hidden: "cannot be shown" },
  );
  assert.equal(defaultName(hidden), "app");
  assert.equal(saveRequest(hidden).body.name, "app");
});
test("a new instance is saved with its whole connection", () => {
  const form = { ...newInstance(), id: "db-1", suffix: "abc" };
  assert.equal(Object.hasOwn(form, "replace"), false);
  assert.deepEqual(saveRequest(form), {
    path: "/instances",
    method: "POST",
    body: {
      id: "db-1",
      name: "sqlite-memory-abc",
      memo: "",
      dsn: "sqlite://:memory:",
    },
  });
  assert.throws(
    () => saveRequest({ ...form, parseError: "Enter a host" }),
    /Enter a host/,
  );
});
test("a test goes to the saved instance until the connection changes", () => {
  const form = editForm(saved, {
    dsn: "postgres://admin@db/app",
    has_secret: true,
  });
  assert.deepEqual(testRequest(form), { path: "/instances/app/test" });
  const port = {
    ...form,
    ...liveConnection({ ...form.connection, port: "6432" }),
  };
  assert.deepEqual(testRequest(port), {
    path: "/instances/app/connection/test",
    body: { dsn: port.dsn },
  });
  assert.deepEqual(
    testRequest({ ...newInstance(), dsn: "sqlite://:memory:" }),
    {
      path: "/connection/test",
      body: { dsn: "sqlite://:memory:" },
    },
  );
  assert.throws(
    () => testRequest({ ...port, parseError: "Enter a host" }),
    /Enter a host/,
  );
  assert.throws(() => testRequest({ ...port, dsn: "" }), /Enter a valid/);
});
