import ConnectionFields from "./ConnectionFields.jsx";
import {
  newInstance,
  buildDSN,
  parseDSN,
  suggestedName,
} from "./connection.mjs";
import React, { useState as S, useEffect, useRef } from "react";
import { createRoot } from "react-dom/client";
import {
  Button,
  Input,
  Modal,
  Switch,
  Card,
  Space,
  Alert,
  Typography,
  Tag,
} from "antd";
import "antd/dist/reset.css";
import "./style.css";
async function api(path, method = "GET", body) {
  const r = await fetch("/api" + path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = r.status === 204 ? {} : await r.json();
  if (!r.ok) throw Error(data.error || "Request failed");
  return data;
}
function App() {
  const savingRef = useRef(false);
  const [saving, savingState] = S(false);
  const [view, V] = S(location.pathname === "/tokens" ? "tokens" : "instances"),
    [instances, I] = S([]),
    [tokens, T] = S([]),
    [def, D] = S(""),
    [error, E] = S(""),
    [form, F] = S(null),
    [secret, Q] = S(""),
    [del, X] = S(null),
    [status, ST] = S({}),
    [browse, B] = S(null),
    [objects, O] = S([]),
    [cursor, C] = S(""),
    [columns, CL] = S(null);
  async function run(fn) {
    try {
      E("");
      await fn();
    } catch (e) {
      E(e.message);
    }
  }
  async function load() {
    const [a, b, c] = await Promise.all([
      api("/instances"),
      api("/tokens"),
      api("/settings"),
    ]);
    I(a.instances || []);
    T(b.tokens || []);
    D(c.default_instance || "");
  }
  useEffect(() => {
    const back = () => {
      V(location.pathname === "/tokens" ? "tokens" : "instances");
      B(null);
      CL(null);
      Q("");
      F(null);
      X(null);
    };
    window.addEventListener("popstate", back);
    run(load);
    return () => window.removeEventListener("popstate", back);
  }, []);
  function nav(v) {
    V(v);
    B(null);
    CL(null);
    Q("");
    history.pushState({}, "", "/" + v);
  }
  async function listing(id, cur = "", group = "") {
    const p = new URLSearchParams({ page_size: "1000" });
    if (cur) p.set("cursor", cur);
    if (group) p.set("group_id", group);
    const d = await api(
      "/instances/" + encodeURIComponent(id) + "/objects?" + p,
    );
    B({ id, group });
    O(d.objects || []);
    C(d.next_cursor || "");
    CL(null);
  }
  return (
    <main>
      <header>
        <div>
          <Typography.Title level={2}>SQLX</Typography.Title>
          <p>Connections and schema</p>
        </div>
        <Space>
          <Button data-testid="nav-instances" onClick={() => nav("instances")}>
            Instances
          </Button>
          <Button data-testid="nav-tokens" onClick={() => nav("tokens")}>
            Access tokens
          </Button>
        </Space>
      </header>
      {error && (
        <Alert
          type="error"
          showIcon
          message={error}
          closable
          onClose={() => E("")}
        />
      )}
      {view === "instances" ? (
        <>
          <h2>Instances</h2>
          <Button
            type="primary"
            data-testid="instance-add"
            onClick={() => F(newInstance())}
          >
            Add instance
          </Button>
          <section>
            {instances.map((i) => (
              <Card
                key={i.id}
                data-testid={"instance-row-" + i.id}
                title={i.name || i.id}
              >
                <p>
                  {i.id} · {i.memo}
                </p>
                <Space wrap>
                  <Tag
                    data-testid="instance-status"
                    data-status={status[i.id]?.ok ? "success" : "unknown"}
                  >
                    {status[i.id]
                      ? status[i.id].ok
                        ? "Connected"
                        : status[i.id].error
                      : i.status || "Not tested"}
                  </Tag>
                  <Tag
                    data-testid="instance-default-state"
                    data-default={String(def === i.id)}
                  >
                    {def === i.id ? "Default" : "Not default"}
                  </Tag>
                  <Button
                    data-testid="instance-test"
                    onClick={() =>
                      run(async () => {
                        const r = await api(
                          "/instances/" + i.id + "/test",
                          "POST",
                        );
                        ST((s) => ({ ...s, [i.id]: r }));
                      })
                    }
                  >
                    Test connection
                  </Button>
                  <Button
                    data-testid="instance-default"
                    onClick={() =>
                      run(async () => {
                        await api("/settings/default", "PUT", {
                          instance: i.id,
                        });
                        await load();
                      })
                    }
                  >
                    Set default
                  </Button>
                  <Button
                    data-testid="instance-browse"
                    onClick={() => run(() => listing(i.id))}
                  >
                    Browse schema
                  </Button>
                  <Button
                    disabled={i.source && i.source !== "managed"}
                    onClick={() =>
                      F({ ...i, kind: "instance", edit: true, dsn: "" })
                    }
                  >
                    Edit
                  </Button>
                  <Button
                    danger
                    data-testid="instance-delete"
                    disabled={i.source && i.source !== "managed"}
                    onClick={() => X({ path: "/instances/" + i.id })}
                  >
                    Delete
                  </Button>
                </Space>
              </Card>
            ))}
          </section>
          {browse && (
            <Card title="Tables and views">
              {objects.map((o, n) => (
                <Button
                  key={n}
                  data-testid={"table-row-" + o.name}
                  onClick={() =>
                    run(async () => {
                      if (o.kind === "table_group")
                        return listing(browse.id, "", o.group_id);
                      CL(
                        await api(
                          "/instances/" +
                            browse.id +
                            "/objects/describe?" +
                            new URLSearchParams({
                              object_name: o.schema
                                ? `${o.schema}.${o.name}`
                                : o.name,
                              object_type: o.type || "table",
                            }),
                        ),
                      );
                    })
                  }
                >
                  {o.kind === "table_group"
                    ? o.prefix + " (possible shards: " + o.member_count + ")"
                    : o.schema
                      ? `${o.schema}.${o.name}`
                      : o.name}
                </Button>
              ))}
              {cursor && (
                <Button
                  onClick={() =>
                    run(() => listing(browse.id, cursor, browse.group))
                  }
                >
                  Next page
                </Button>
              )}
              {columns && (
                <pre data-testid="table-columns">
                  {JSON.stringify(columns, null, 2)}
                </pre>
              )}
            </Card>
          )}
        </>
      ) : (
        <>
          <h2>Access tokens</h2>
          <p>Database account permissions govern access.</p>
          <Button
            data-testid="token-add"
            type="primary"
            onClick={() => {
              Q("");
              F({ kind: "token", name: "", allow_execute: false });
            }}
          >
            Create token
          </Button>
          {secret && (
            <Alert
              message="Copy now. This token is shown only once."
              description={<code data-testid="token-secret">{secret}</code>}
            />
          )}
          <section>
            {tokens.map((t) => (
              <Card
                key={t.id}
                data-testid={"token-row-" + t.name}
                title={t.name}
              >
                <Tag>{t.allow_execute ? "Allow writes" : "Read only"}</Tag>
                <Button
                  danger
                  data-testid="token-revoke"
                  onClick={() => X({ path: "/tokens/" + t.id })}
                >
                  Revoke
                </Button>
              </Card>
            ))}
          </section>
        </>
      )}
      <Modal
        open={!!form}
        title={
          form?.kind === "token"
            ? "Create access token"
            : form?.edit
              ? "Edit instance"
              : "Add instance"
        }
        onCancel={() => F(null)}
        footer={null}
        destroyOnHidden
      >
        {form && error && <Alert type="error" showIcon message={error} />}
        {form && (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              if (savingRef.current) return;
              savingRef.current = true;
              savingState(true);
              run(async () => {
                if (form.kind === "token") {
                  const r = await api("/tokens", "POST", {
                    name: form.name,
                    allow_execute: form.allow_execute,
                  });
                  Q(r.token);
                } else {
                  const { kind, edit, dsn, ...rest } = form;
                  const connectionDSN = !edit || form.replace ? dsn : undefined;
                  if (
                    (!edit || form.replace) &&
                    (!connectionDSN || form.parseError)
                  )
                    throw Error(
                      form.parseError || "Enter a valid connection string",
                    );
                  if (connectionDSN) parseDSN(connectionDSN);
                  const name =
                    rest.name.trim() ||
                    (connectionDSN
                      ? suggestedName(
                          parseDSN(connectionDSN),
                          form.suffix || "db",
                        )
                      : rest.id);
                  const body = { name, memo: rest.memo };
                  if (!edit) body.id = rest.id;
                  if (connectionDSN) body.dsn = connectionDSN;
                  await api(
                    "/instances" + (edit ? "/" + rest.id : ""),
                    edit ? "PATCH" : "POST",
                    body,
                  );
                }
                F(null);
                await load();
              }).finally(() => {
                savingRef.current = false;
                savingState(false);
              });
            }}
          >
            {form.kind === "instance" && (
              <label>
                ID
                <Input
                  required
                  disabled={form.edit}
                  data-testid="instance-id"
                  value={form.id}
                  onChange={(e) => F({ ...form, id: e.target.value })}
                />
              </label>
            )}
            <label>
              {form.kind === "instance" ? "Instance name" : "Token name"}
              <Input
                required={form.kind === "token"}
                placeholder={
                  form.kind === "instance" && form.connection
                    ? suggestedName(form.connection, form.suffix || "db")
                    : ""
                }
                data-testid={form.kind + "-name"}
                value={form.name}
                onChange={(e) => F({ ...form, name: e.target.value })}
              />
            </label>
            {form.kind === "instance" ? (
              <>
                <ConnectionFields form={form} set={F} />
                <label>
                  Notes
                  <Input
                    value={form.memo}
                    onChange={(e) => F({ ...form, memo: e.target.value })}
                  />
                </label>
              </>
            ) : (
              <label>
                Allow writes{" "}
                <Switch
                  aria-label="Allow writes"
                  data-testid="token-allow-execute"
                  checked={form.allow_execute}
                  onChange={(v) => F({ ...form, allow_execute: v })}
                />
              </label>
            )}
            <Button
              type="primary"
              htmlType="submit"
              loading={saving}
              disabled={
                form.kind === "instance" &&
                (!form.edit || form.replace) &&
                (!form.dsn || !!form.parseError)
              }
              data-testid={form.kind + "-save"}
            >
              Save
            </Button>
          </form>
        )}
      </Modal>
      <Modal
        open={!!del}
        title="Delete or revoke this item?"
        onCancel={() => X(null)}
        footer={
          <Button
            danger
            data-testid="confirm-delete"
            onClick={() =>
              run(async () => {
                await api(del.path, "DELETE");
                X(null);
                Q("");
                B(null);
                await load();
              })
            }
          >
            Confirm
          </Button>
        }
      >
        This removes the selected item.
      </Modal>
    </main>
  );
}
createRoot(document.getElementById("root")).render(<App />);
