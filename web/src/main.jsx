import { ChangePasswordDialog, SignInDialog } from "./AdminDialogs.jsx";
import ConnectionFields from "./ConnectionFields.jsx";
import TokenAddresses from "./TokenAddresses.jsx";
import IconButton from "./IconButton.jsx";
import {
  AddIcon,
  BrandIcon,
  BrowseIcon,
  DefaultIcon,
  DeleteIcon,
  EditIcon,
  InstanceIcon,
  IsDefaultIcon,
  NextIcon,
  ObjectIcon,
  PasswordIcon,
  ReadOnlyIcon,
  SaveIcon,
  ScopeIcon,
  SignInIcon,
  SignOutIcon,
  StatusIcon,
  TestIcon,
  TokenIcon,
  WritesIcon,
  withIcon,
} from "./icons.jsx";
import { statusView } from "./presentation.mjs";
import { addressIds, scopeRequest, scopeTags } from "./tokenScope.mjs";
import {
  AuthRequired,
  SignedOut,
  createAdminApi,
  storageTokenStore,
} from "./adminApi.mjs";
import { createSignIn, loadStatus } from "./adminSession.mjs";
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
  Radio,
  Select,
  Switch,
  Card,
  Space,
  Alert,
  Typography,
  Tag,
  Tooltip,
} from "antd";
import "antd/dist/reset.css";
import "./style.css";
// The session that signing in gave stays in this browser until sign-out;
// the password itself is never kept. Reading localStorage can throw when site
// data is blocked; the store then keeps the session in memory.
let browserStorage;
try {
  browserStorage = window.localStorage;
} catch {
  browserStorage = undefined;
}
const tokenStore = storageTokenStore(browserStorage);
const browserFetch = (url, init) => window.fetch(url, init);
// InstanceStatus shows whether an instance could be reached as an icon, whose
// name opens on hover. A failure also says why beside its icon: the reason
// has to be readable at once, not found by hovering. data-status is "success"
// only for a test just run from this page that passed.
function InstanceStatus({ instance, tested }) {
  const { kind, label } = statusView(instance, tested);
  const marks = {
    "data-testid": "instance-status",
    "data-status": tested?.ok ? "success" : "unknown",
  };
  if (kind === "error")
    return (
      <span className="instance-failure" {...marks}>
        <StatusIcon kind={kind} /> {label}
      </span>
    );
  return (
    <Tooltip title={label}>
      <span role="img" aria-label={label} {...marks}>
        <StatusIcon kind={kind} />
      </span>
    </Tooltip>
  );
}
function App() {
  // login holds the open sign-in prompt: why it is shown and how to answer it.
  // admin is what the server says about its admin password, once this page is
  // signed in; changing is the dialog that changes it, and changed the notice
  // that it was.
  const [login, setLogin] = S(null),
    [authNeeded, setAuthNeeded] = S(false),
    [admin, setAdmin] = S(null),
    [changing, setChanging] = S(false),
    [changed, setChanged] = S(false);
  const client = useRef(null),
    signIn = useRef(null),
    adminTurn = useRef(0);
  client.current ??= createAdminApi({
    fetch: browserFetch,
    store: tokenStore,
    login: (reason) => new Promise((resolve) => setLogin({ reason, resolve })),
  });
  signIn.current ??= createSignIn({ fetch: browserFetch });
  const {
    api,
    request,
    signOut: forgetToken,
    changePassword,
  } = client.current;
  // answerLogin ends the prompt with the session that signing in gave, or with
  // nothing when the user gave up.
  function answerLogin(token) {
    login?.resolve(token);
    setLogin(null);
  }
  // refreshAdmin asks the server about its admin password. Only the latest
  // answer counts, and none after a sign-out.
  async function refreshAdmin() {
    const turn = ++adminTurn.current;
    const status = await loadStatus(browserFetch);
    if (adminTurn.current === turn) setAdmin(status);
  }
  const savingRef = useRef(false);
  const [saving, savingState] = S(false);
  const [view, V] = S(location.pathname === "/tokens" ? "tokens" : "instances"),
    [instances, I] = S([]),
    [tokens, T] = S([]),
    [def, D] = S(""),
    [error, E] = S(""),
    [form, F] = S(null),
    [issued, Q] = S(null),
    [del, X] = S(null),
    [status, ST] = S({}),
    [browse, B] = S(null),
    [objects, O] = S([]),
    [cursor, C] = S(""),
    [columns, CL] = S(null);
  async function run(fn) {
    try {
      E("");
      setAuthNeeded(false);
      await fn();
    } catch (e) {
      // A reply that arrived after sign-out is dropped without a message.
      if (e instanceof SignedOut) return;
      E(e.message);
      setAuthNeeded(e instanceof AuthRequired);
    }
  }
  // signOut forgets the session and everything loaded with it. Replies to
  // requests still in flight are dropped, so nothing comes back on screen.
  function signOut() {
    forgetToken();
    adminTurn.current++;
    setAdmin(null);
    setChanging(false);
    setChanged(false);
    I([]);
    T([]);
    D("");
    ST({});
    B(null);
    O([]);
    C("");
    CL(null);
    Q(null);
    run(start);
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
  // start loads what the page shows once it is signed in: the lists, and what
  // the server says about its password, which decides whether it can be changed.
  async function start() {
    await load();
    await refreshAdmin();
  }
  useEffect(() => {
    const back = () => {
      V(location.pathname === "/tokens" ? "tokens" : "instances");
      B(null);
      CL(null);
      Q(null);
      F(null);
      X(null);
    };
    window.addEventListener("popstate", back);
    run(start);
    return () => window.removeEventListener("popstate", back);
  }, []);
  function nav(v) {
    V(v);
    B(null);
    CL(null);
    Q(null);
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
          <Typography.Title level={2}>
            {withIcon(<BrandIcon />, "SQLX")}
          </Typography.Title>
          <p>Connections and schema</p>
        </div>
        <Space>
          <IconButton
            data-testid="nav-instances"
            label="Instances"
            icon={<InstanceIcon />}
            aria-current={view === "instances" ? "page" : undefined}
            onClick={() => nav("instances")}
          />
          <IconButton
            data-testid="nav-tokens"
            label="Access tokens"
            icon={<TokenIcon />}
            aria-current={view === "tokens" ? "page" : undefined}
            onClick={() => nav("tokens")}
          />
          {admin?.ok && admin.password && (
            <IconButton
              data-testid="admin-change-password"
              label="Change password"
              icon={<PasswordIcon />}
              onClick={() => {
                setChanged(false);
                setChanging(true);
              }}
            />
          )}
          <IconButton
            data-testid="admin-sign-out"
            label="Sign out"
            icon={<SignOutIcon />}
            onClick={signOut}
          />
        </Space>
      </header>
      {error && (
        <Alert
          type="error"
          showIcon
          message={error}
          action={
            authNeeded && (
              <IconButton
                size="small"
                data-testid="admin-sign-in"
                label="Sign in"
                icon={<SignInIcon />}
                onClick={() => run(start)}
              />
            )
          }
          closable
          onClose={() => E("")}
        />
      )}
      {changed && (
        <Alert
          type="success"
          showIcon
          data-testid="admin-password-changed"
          message="Password changed. Every other session was signed out."
          closable
          onClose={() => setChanged(false)}
        />
      )}
      {view === "instances" ? (
        <>
          <h2>{withIcon(<InstanceIcon />, "Instances")}</h2>
          <IconButton
            type="primary"
            data-testid="instance-add"
            label="Add instance"
            icon={<AddIcon />}
            onClick={() => F(newInstance())}
          />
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
                  <InstanceStatus instance={i} tested={status[i.id]} />
                  <span
                    data-testid="instance-default-state"
                    data-default={String(def === i.id)}
                  >
                    <IconButton
                      data-testid="instance-default"
                      label={def === i.id ? "Default instance" : "Set default"}
                      icon={def === i.id ? <IsDefaultIcon /> : <DefaultIcon />}
                      onClick={() =>
                        run(async () => {
                          await api("/settings/default", "PUT", {
                            instance: i.id,
                          });
                          await load();
                        })
                      }
                    />
                  </span>
                  <IconButton
                    data-testid="instance-test"
                    label="Test connection"
                    icon={<TestIcon />}
                    onClick={() =>
                      run(async () => {
                        const r = await api(
                          "/instances/" + i.id + "/test",
                          "POST",
                        );
                        ST((s) => ({ ...s, [i.id]: r }));
                      })
                    }
                  />
                  <IconButton
                    data-testid="instance-browse"
                    label="Browse schema"
                    icon={<BrowseIcon />}
                    onClick={() => run(() => listing(i.id))}
                  />
                  <IconButton
                    data-testid="instance-edit"
                    label="Edit"
                    icon={<EditIcon />}
                    disabled={i.source && i.source !== "managed"}
                    onClick={() =>
                      F({ ...i, kind: "instance", edit: true, dsn: "" })
                    }
                  />
                  <IconButton
                    danger
                    data-testid="instance-delete"
                    label="Delete"
                    icon={<DeleteIcon />}
                    disabled={i.source && i.source !== "managed"}
                    onClick={() =>
                      X({ path: "/instances/" + i.id, instance: true })
                    }
                  />
                </Space>
              </Card>
            ))}
          </section>
          {browse && (
            <Card title={withIcon(<BrowseIcon />, "Tables and views")}>
              {objects.map((o, n) => (
                <Button
                  key={n}
                  data-testid={"table-row-" + o.name}
                  icon={<ObjectIcon kind={o.kind} type={o.type} />}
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
                <IconButton
                  data-testid="table-next"
                  label="Next page"
                  icon={<NextIcon />}
                  onClick={() =>
                    run(() => listing(browse.id, cursor, browse.group))
                  }
                />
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
          <h2>{withIcon(<TokenIcon />, "Access tokens")}</h2>
          <p>Database account permissions govern access.</p>
          <IconButton
            data-testid="token-add"
            type="primary"
            label="Create token"
            icon={<AddIcon />}
            onClick={() => {
              Q(null);
              F({
                kind: "token",
                name: "",
                allow_execute: false,
                all_instances: true,
                instances: [],
              });
            }}
          />
          {issued && (
            <Alert
              type="warning"
              showIcon
              message="Copy now. This token is shown only once."
              description={
                <>
                  <Typography.Text copyable={{ text: issued.token }}>
                    <code data-testid="token-secret">{issued.token}</code>
                  </Typography.Text>
                  <TokenAddresses
                    token={issued.token}
                    all={issued.all_instances !== false}
                    ids={addressIds(
                      issued,
                      instances.map((i) => i.id),
                    )}
                  />
                </>
              }
            />
          )}
          <section>
            {tokens.map((t) => (
              <Card
                key={t.id}
                data-testid={"token-row-" + t.name}
                title={t.name}
              >
                <Tag
                  icon={t.allow_execute ? <WritesIcon /> : <ReadOnlyIcon />}
                >
                  {t.allow_execute ? "Allow writes" : "Read only"}
                </Tag>
                <span data-testid="token-scope">
                  {scopeTags(t).map(({ kind, label, warning }) => (
                    <Tag
                      key={label}
                      color={warning ? "warning" : "blue"}
                      icon={<ScopeIcon kind={kind} />}
                    >
                      {label}
                    </Tag>
                  ))}
                </span>
                <IconButton
                  danger
                  data-testid="token-revoke"
                  label="Revoke"
                  icon={<DeleteIcon />}
                  onClick={() => X({ path: "/tokens/" + t.id })}
                />
              </Card>
            ))}
          </section>
        </>
      )}
      <Modal
        open={!!form}
        title={
          form?.kind === "token"
            ? withIcon(<TokenIcon />, "Create access token")
            : form?.edit
              ? withIcon(<EditIcon />, "Edit instance")
              : withIcon(<AddIcon />, "Add instance")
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
                    ...scopeRequest({
                      all: form.all_instances,
                      ids: form.instances,
                    }),
                  });
                  Q(r);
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
                <ConnectionFields form={form} set={F} request={request} />
                <label>
                  Notes
                  <Input
                    value={form.memo}
                    onChange={(e) => F({ ...form, memo: e.target.value })}
                  />
                </label>
              </>
            ) : (
              <>
                <label>
                  Allow writes{" "}
                  <Switch
                    aria-label="Allow writes"
                    data-testid="token-allow-execute"
                    checked={form.allow_execute}
                    onChange={(v) => F({ ...form, allow_execute: v })}
                  />
                </label>
                <Radio.Group
                  data-testid="token-scope-choice"
                  value={form.all_instances ? "all" : "some"}
                  onChange={(e) =>
                    F({ ...form, all_instances: e.target.value === "all" })
                  }
                  options={[
                    {
                      value: "all",
                      label: "Every instance, including ones added later",
                    },
                    {
                      value: "some",
                      label: "Only the instances chosen here",
                      disabled: instances.length === 0,
                    },
                  ]}
                />
                {!form.all_instances && (
                  <label data-testid="token-instances">
                    Instances
                    <Select
                      mode="multiple"
                      style={{ width: "100%" }}
                      placeholder="Choose instances"
                      value={form.instances}
                      onChange={(ids) => F({ ...form, instances: ids })}
                      options={instances.map((i) => ({
                        value: i.id,
                        label: i.id,
                      }))}
                    />
                  </label>
                )}
              </>
            )}
            <IconButton
              type="primary"
              htmlType="submit"
              loading={saving}
              disabled={
                form.kind === "instance" &&
                (!form.edit || form.replace) &&
                (!form.dsn || !!form.parseError)
              }
              data-testid={form.kind + "-save"}
              label="Save"
              icon={<SaveIcon />}
            />
          </form>
        )}
      </Modal>
      <Modal
        open={!!del}
        title={withIcon(<DeleteIcon />, "Delete or revoke this item?")}
        onCancel={() => X(null)}
        footer={
          <IconButton
            danger
            data-testid="confirm-delete"
            label="Confirm"
            icon={<DeleteIcon />}
            onClick={() =>
              run(async () => {
                await api(del.path, "DELETE");
                X(null);
                Q(null);
                B(null);
                await load();
              })
            }
          />
        }
      >
        This removes the selected item.
        {del?.instance && (
          <p data-testid="delete-instance-tokens">
            Tokens limited to this instance lose it for good: an instance added
            later under the same ID is not theirs.
          </p>
        )}
      </Modal>
      <ChangePasswordDialog
        open={changing}
        changePassword={changePassword}
        onChanged={() => {
          setChanging(false);
          setChanged(true);
          refreshAdmin();
        }}
        onClose={() => setChanging(false)}
      />
      <SignInDialog
        prompt={login}
        flow={signIn.current}
        onSignedIn={answerLogin}
        onCancel={() => answerLogin(null)}
      />
    </main>
  );
}
createRoot(document.getElementById("root")).render(<App />);
