import React, { useEffect, useRef, useState } from "react";
import { Input, Select, Switch, Alert, Button, Tag, Space } from "antd";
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
export default function ConnectionFields({ form, set }) {
  const c = form.connection || blank();
  const [result, R] = useState(null),
    [loading, L] = useState(false);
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
      ? "sqlite:///data/app.db 或 sqlite://:memory:"
      : `${c.type}://user:password@localhost:${ports[c.type]}${c.type === "sqlserver" ? "?database=app" : "/app"}`;
  async function testConnection() {
    const id = ++serial.current;
    L(true);
    R(null);
    try {
      const unchanged = form.edit && !form.replace;
      if (!unchanged) {
        if (form.parseError || !form.dsn)
          throw Error(form.parseError || "请输入有效连接字符串");
        parseDSN(form.dsn);
      }
      const response = await fetch(
        unchanged
          ? "/api/instances/" + encodeURIComponent(form.id) + "/test"
          : "/api/connection/test",
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: unchanged ? undefined : JSON.stringify({ dsn: form.dsn }),
        },
      );
      const data = await response.json();
      if (id !== serial.current) return;
      R(
        response.ok && data.ok
          ? { ok: true, message: "连接成功" }
          : { ok: false, message: data.error || "连接失败" },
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
          <Alert message="默认保留现有连接。凭据不会回传；替换时请完整填写新连接，空密码表示使用空密码。" />
          <label>
            替换连接{" "}
            <Switch
              aria-label="替换连接"
              data-testid="connection-replace"
              checked={!!form.replace}
              onChange={(replace) => {
                serial.current++;
                set({
                  ...form,
                  replace,
                  ...liveConnection({ ...blank(), ...suggestions("mysql") }),
                });
              }}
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
                .filter((t) => t !== "postgresql" || c.type === "postgresql")
                .map((value) => ({
                  value,
                  label: labels[value],
                  title: value,
                }))}
              onChange={(type) => change(switchType(c, type))}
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
                ["database", "目标数据库名"],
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
                        {value || "默认（不传）"}
                      </Tag.CheckableTag>
                    ))}
                  </Space>
                  <p>{optionHint(key, selected)}</p>
                </div>
              );
            })}
            <label>
              完整连接参数
              <Input
                data-testid="connection-params"
                value={c.params}
                onChange={(e) => update("params", e.target.value)}
              />
            </label>
            <p>
              使用 &amp; 分隔 key=value，例如
              application_name=my%20app&amp;connect_timeout=10。空格和逗号等值请百分号编码，勿用空格或逗号分隔参数。未知参数会保留；切换数据库类型后请确认自定义参数适用于新数据库。
            </p>
          </details>
          <label>
            连接字符串（明文，可直接编辑或粘贴）
            <Input
              data-testid="instance-dsn"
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
          {form.parseError && <Alert type="error" message={form.parseError} />}
          <p>
            示例：{example}。
            {c.type !== "sqlite" &&
              "用户名和数据库为常用建议，可按实际配置修改；目标数据库必须已存在，不会自动创建。不会自动填入密码。连接字符串包含凭据，请勿分享。"}
          </p>
        </>
      )}
      <Button
        data-testid="connection-test"
        loading={loading}
        disabled={
          (!form.edit || form.replace) && (!form.dsn || !!form.parseError)
        }
        onClick={testConnection}
      >
        测试连接
      </Button>
      {result && (
        <Alert
          data-testid="connection-test-result"
          type={result.ok ? "success" : "error"}
          message={result.message}
        />
      )}
    </>
  );
}
