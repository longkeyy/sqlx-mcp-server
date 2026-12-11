import React, { useEffect, useRef, useState } from "react";
import { Input, Radio, Popover, Switch, Alert, Button, Tag, Space } from "antd";
import {
  optionHint,
  ports,
  labels,
  blank,
  parseDSN,
  buildDSN,
  switchType,
  withParam,
  optionsFor,
  liveConnection,
  suggestions,
} from "./connection.mjs";
import IconButton from "./IconButton.jsx";
import {
  AddressIcon,
  DatabaseIcon,
  FileIcon,
  HostIcon,
  MemoryIcon,
  MoreIcon,
  PasswordIcon,
  PathIcon,
  PortIcon,
  SettingsIcon,
  TestIcon,
  UserIcon,
} from "./icons.jsx";
// request sends a management API call and returns the response; see
// adminApi.mjs.
export default function ConnectionFields({ form, set, request }) {
  const c = form.connection || blank();
  const [result, R] = useState(null),
    [loading, L] = useState(false),
    [picker, P] = useState(false);
  const serial = useRef(0);
  const target = form.edit && !form.replace ? "existing:" + form.id : form.dsn;
  useEffect(() => {
    serial.current++;
    R(null);
    L(false);
    return () => {
      serial.current++;
    };
  }, [target, form.replace]);
  const change = (next) => {
    serial.current++;
    R(null);
    L(false);
    set({ ...form, ...liveConnection(next) });
  };
  const update = (key, value) => change({ ...c, [key]: value });
  const example =
    c.type === "sqlite"
      ? "sqlite:///data/app.db or sqlite://:memory:"
      : `${c.type}://user:password@localhost:${ports[c.type]}${c.type === "sqlserver" ? "?database=app" : "/app"}`;
  async function testConnection() {
    const id = ++serial.current;
    L(true);
    R(null);
    try {
      const unchanged = form.edit && !form.replace;
      if (!unchanged) {
        if (form.parseError || !form.dsn)
          throw Error(form.parseError || "Enter a valid connection string");
        parseDSN(form.dsn);
      }
      const response = await request(
        unchanged
          ? "/instances/" + encodeURIComponent(form.id) + "/test"
          : "/connection/test",
        "POST",
        unchanged ? undefined : { dsn: form.dsn },
      );
      const data = await response.json();
      if (id !== serial.current) return;
      R(
        response.ok && data.ok
          ? { ok: true, message: "Connected" }
          : { ok: false, message: data.error || "Connection failed" },
      );
    } catch (e) {
      if (id === serial.current) R({ ok: false, message: e.message });
    } finally {
      if (id === serial.current) L(false);
    }
  }
  return (
    <>
      {form.edit && (
        <>
          <Alert
            showIcon
            message="Keep existing connection. Replacing requires full credentials."
          />
          <label>
            Replace connection{" "}
            <Switch
              aria-label="Replace connection"
              data-testid="connection-replace"
              checked={!!form.replace}
              onChange={(replace) => {
                serial.current++;
                set({
                  ...form,
                  replace,
                  ...liveConnection({
                    ...blank("sqlite"),
                    sqliteMode: "memory",
                  }),
                });
              }}
            />
          </label>
        </>
      )}
      {(!form.edit || form.replace) && (
        <>
          <label>Database type</label>
          <Popover
            trigger="click"
            open={picker}
            onOpenChange={P}
            placement="bottomLeft"
            content={
              <div className="database-picker-groups">
                {Object.entries({
                  "MySQL-compatible": [
                    "mysql",
                    "mariadb",
                    "percona",
                    "tidb",
                    "doris",
                    "oceanbase",
                    "starrocks",
                  ],
                  "PostgreSQL-compatible": [
                    "postgres",
                    "cockroach",
                    "greenplum",
                    "opengauss",
                    "mogdb",
                  ],
                  Other: ["sqlite", "sqlserver", "clickhouse"],
                }).map(([group, types]) => (
                  <div key={group} role="group" aria-label={group}>
                    <p>{group}</p>
                    <div className="database-picker">
                      {types.map((type) => (
                        <Button
                          key={type}
                          title={type}
                          type={
                            (c.type === "postgresql" ? "postgres" : c.type) ===
                            type
                              ? "primary"
                              : "default"
                          }
                          onClick={() => {
                            change(switchType(c, type));
                            P(false);
                          }}
                        >
                          {labels[type]}
                        </Button>
                      ))}
                    </div>
                  </div>
                ))}
              </div>
            }
          >
            <Button
              data-testid="connection-type"
              aria-label="Database type"
              aria-expanded={picker}
              icon={<MoreIcon />}
              iconPosition="end"
            >
              {labels[c.type]}
            </Button>
          </Popover>
          {c.type === "sqlite" ? (
            <>
              <label>Storage</label>
              <Radio.Group
                data-testid="connection-storage"
                aria-label="SQLite storage"
                value={c.sqliteMode}
                onChange={(e) => update("sqliteMode", e.target.value)}
                optionType="button"
                buttonStyle="solid"
                options={[
                  {
                    value: "memory",
                    label: (
                      <>
                        <MemoryIcon /> Memory
                      </>
                    ),
                  },
                  {
                    value: "file",
                    label: (
                      <>
                        <FileIcon /> File
                      </>
                    ),
                  },
                ]}
              />
              <p>
                {c.sqliteMode === "memory"
                  ? "Memory: cleared when connections close"
                  : "File: server-side path"}
              </p>
              {c.sqliteMode === "file" && (
                <label>
                  File path
                  <Input
                    data-testid="connection-path"
                    prefix={<PathIcon />}
                    value={c.path}
                    placeholder="/data/app.db"
                    onChange={(e) => update("path", e.target.value)}
                  />
                </label>
              )}
            </>
          ) : (
            <div className="connection-grid">
              {[
                ["host", "Host", <HostIcon />],
                ["port", "Port", <PortIcon />],
                ["user", "Username", <UserIcon />],
                ["password", "Password", <PasswordIcon />],
                ["database", "Database", <DatabaseIcon />],
              ].map(([key, label, icon]) => (
                <label key={key}>
                  {label}
                  {key === "password" ? (
                    <Input.Password
                      aria-label={label}
                      data-testid={"connection-" + key}
                      prefix={icon}
                      value={c[key]}
                      onChange={(e) => update(key, e.target.value)}
                    />
                  ) : (
                    <Input
                      data-testid={"connection-" + key}
                      prefix={icon}
                      value={c[key]}
                      onChange={(e) => update(key, e.target.value)}
                    />
                  )}
                </label>
              ))}
            </div>
          )}
          {c.type === "sqlserver" && (
            <label>
              SQL Server instance (optional)
              <Input
                value={c.instance}
                onChange={(e) => update("instance", e.target.value)}
              />
            </label>
          )}
          <details>
            <summary>
              <SettingsIcon /> Advanced parameters
            </summary>
            {Object.entries(optionsFor(c.type)).map(([key, values]) => {
              const selected = new URLSearchParams(c.params).get(key) || "";
              return (
                <div key={key}>
                  <p>{key}</p>
                  <Space wrap role="radiogroup" aria-label={key}>
                    {[
                      "",
                      ...values,
                      ...(selected && !values.includes(selected)
                        ? [selected]
                        : []),
                    ].map((value) => (
                      <Tag.CheckableTag
                        key={value}
                        role="radio"
                        aria-checked={selected === value}
                        tabIndex={0}
                        checked={selected === value}
                        onChange={() =>
                          update("params", withParam(c.params, key, value))
                        }
                        onKeyDown={(e) => {
                          if (e.key === "Enter" || e.key === " ") {
                            e.preventDefault();
                            update("params", withParam(c.params, key, value));
                          }
                        }}
                      >
                        {value || "Default (omit)"}
                      </Tag.CheckableTag>
                    ))}
                  </Space>
                  <p>{optionHint(key, selected)}</p>
                </div>
              );
            })}
            <label>
              Parameters
              <Input
                data-testid="connection-params"
                value={c.params}
                onChange={(e) => update("params", e.target.value)}
              />
            </label>
            <p>
              key=value&amp;key2=value2. URL-encode spaces and special
              characters.
            </p>
          </details>
          <label>
            Connection string (paste here)
            <Input
              data-testid="instance-dsn"
              prefix={<AddressIcon />}
              value={form.dsn}
              placeholder={example}
              onChange={(e) => {
                serial.current++;
                R(null);
                L(false);
                const dsn = e.target.value;
                try {
                  const parsed = parseDSN(dsn);
                  buildDSN(parsed);
                  set({ ...form, dsn, connection: parsed, parseError: "" });
                } catch (err) {
                  set({ ...form, dsn, parseError: err.message });
                }
              }}
            />
          </label>
          {form.parseError && (
            <Alert type="error" showIcon message={form.parseError} />
          )}
        </>
      )}
      <IconButton
        data-testid="connection-test"
        label="Test connection"
        icon={<TestIcon />}
        loading={loading}
        disabled={
          (!form.edit || form.replace) && (!form.dsn || !!form.parseError)
        }
        onClick={testConnection}
      />
      {result && (
        <Alert
          data-testid="connection-test-result"
          type={result.ok ? "success" : "error"}
          showIcon
          message={result.message}
        />
      )}
    </>
  );
}
