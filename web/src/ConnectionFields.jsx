import React from "react";
import { Input, Select, Switch, Alert, Button } from "antd";
import { ports, blank, parseDSN, buildDSN } from "./connection.mjs";
export default function ConnectionFields({ form, set }) {
  const c = form.connection || blank();
  const example =
    c.type === "sqlite"
      ? "sqlite:///data/app.db 或 sqlite://:memory:"
      : `${c.type}://user:password@localhost:${ports[c.type]}${c.type === "sqlserver" ? "?database=app" : "/app"}`;
  const update = (key, value) => {
    const next = { ...c, [key]: value };
    set({ ...form, connection: next, dsn: "", parseError: "" });
  };
  return (
    <>
      {form.edit && (
        <>
          <Alert message="现有连接和密码不会回传。默认保持连接不变；替换时请完整填写新连接，空密码表示新连接使用空密码。" />
          <label>
            替换连接{" "}
            <Switch
              aria-label="替换连接"
              data-testid="connection-replace"
              checked={!!form.replace}
              onChange={(replace) =>
                set({ ...form, replace, dsn: "", connection: blank() })
              }
            />
          </label>
        </>
      )}
      {(!form.edit || form.replace) && (
        <>
          <label htmlFor="connection-type-input">
            数据库类型
            <Select
              id="connection-type-input"
              virtual={false}
              aria-label="数据库类型"
              data-testid="connection-type"
              style={{ width: "100%" }}
              value={c.type}
              options={Object.keys(ports)
                .filter(
                  (type) => type !== "postgresql" || c.type === "postgresql",
                )
                .map((value) => ({
                  value,
                  label: value,
                }))}
              onChange={(type) =>
                set({
                  ...form,
                  connection: { ...c, type, port: String(ports[type]) },
                  dsn: "",
                  parseError: "",
                })
              }
            />
          </label>
          {c.type === "sqlite" ? (
            <>
              <label htmlFor="connection-storage-input">
                存储方式
                <Select
                  id="connection-storage-input"
                  data-testid="connection-storage"
                  aria-label="SQLite 存储方式"
                  value={c.sqliteMode}
                  options={[
                    { value: "file", label: "文件" },
                    { value: "memory", label: "内存（关闭连接后丢失）" },
                  ]}
                  onChange={(v) => update("sqliteMode", v)}
                />
              </label>
              {c.sqliteMode === "file" && (
                <label>
                  服务器文件路径
                  <Input
                    data-testid="connection-path"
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
                ["host", "主机"],
                ["port", "端口"],
                ["user", "用户名"],
                ["password", "密码"],
                ["database", "数据库名"],
              ].map(([key, label]) => (
                <label key={key}>
                  {label}
                  {key === "password" ? (
                    <Input.Password
                      data-testid={"connection-" + key}
                      value={c[key]}
                      onChange={(e) => update(key, e.target.value)}
                    />
                  ) : (
                    <Input
                      data-testid={"connection-" + key}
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
              SQL Server 实例（可选）
              <Input
                value={c.instance}
                onChange={(e) => update("instance", e.target.value)}
              />
            </label>
          )}
          <details>
            <summary>高级连接参数</summary>
            <label>
              连接参数
              <Input
                value={c.params}
                placeholder={
                  c.type === "sqlite"
                    ? "mode=ro"
                    : c.type === "sqlserver"
                      ? "encrypt=true"
                      : [
                            "mysql",
                            "mariadb",
                            "percona",
                            "tidb",
                            "doris",
                            "oceanbase",
                            "starrocks",
                          ].includes(c.type)
                        ? "charset=utf8mb4"
                        : c.type === "clickhouse"
                          ? "secure=true"
                          : "sslmode=require"
                }
                onChange={(e) => update("params", e.target.value)}
              />
            </label>
          </details>
          <label>
            直接粘贴 DSN（优先使用，自动解析到上方）
            <Input.Password
              data-testid="instance-dsn"
              value={form.dsn}
              placeholder={example}
              onChange={(e) => {
                const dsn = e.target.value;
                try {
                  set({
                    ...form,
                    dsn,
                    connection: dsn ? parseDSN(dsn) : c,
                    parseError: "",
                  });
                } catch {
                  set({
                    ...form,
                    dsn,
                    parseError:
                      "无法解析；请检查 URL 格式，或修正字段后重新生成。",
                  });
                }
              }}
            />
          </label>
          {form.parseError && <Alert type="error" message={form.parseError} />}
          <Button
            onClick={() => {
              try {
                set({ ...form, dsn: buildDSN(c), parseError: "" });
              } catch (e) {
                set({ ...form, parseError: e.message });
              }
            }}
          >
            由字段生成 DSN
          </Button>
          <p>
            示例：{example}。
            {c.type !== "sqlite" && "密码中的 @ 等字符须编码。"}
          </p>
        </>
      )}
    </>
  );
}
