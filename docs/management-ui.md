# Management UI and multi-instance MCP

Build with `make build` (Go 1.26+, Node 22.22+). `make release` embeds the same UI
into each platform binary. `docker build -t sqlx-mcp .` builds frontend assets in
a separate Node stage; runtime needs neither Node nor external static files.

Run `dist/sql-mcp serve --listen 127.0.0.1:8088 --data-dir ./data` and open the
address in a browser. The UI manages instances, connection tests, default
selection, metadata browsing and tokens. There is no SQL editor or row-data viewer.

Every `/api/...` call needs a credential as `Authorization: Bearer <token>`: a
session that signing in with the admin password hands out, or `ADMIN_TOKEN`
(`--admin-token`, at least 16 visible ASCII characters, other than `AUTH_TOKEN`)
for scripts and containers.

The first visit to the UI asks you to choose the password, twice (10 to 256
characters, not `AUTH_TOKEN`); after that the UI asks for it to sign in. The
server keeps only an argon2id hash of it, in `<data-dir>/admin-password.hash`
(mode `0600`), and logs whether a password is set, never the password. While
`ADMIN_TOKEN` is set nobody is invited to choose a password, and the token signs
in instead. **Whoever opens the UI first chooses the password**, from any
address: where others can reach the port, set `ADMIN_TOKEN` first, or open the
UI yourself right after the start. `serve` warns at startup when that is the
case and the listener is not on a loopback address. Choosing the password needs
the page to be opened by `localhost`, an IP address or a name in
`ALLOWED_HOSTS`, or it answers 403.

Signing in trades the password for a session token that lasts 24 hours. The UI
keeps it in the browser's local storage, and forgets it when you click the
**Sign out** icon, along with everything loaded with it; a restart of the server,
or a change of the password, ends every session and the UI asks again. The
**Change password** icon asks for the current password and the new one twice,
and ends the other sessions. After 5 wrong passwords from one address the
dialog shows a wait that doubles from 1 second up to 5 minutes. If you forget
the password, run `sql-mcp admin reset-password` on the host of the server (see
the README); it works while the server runs.

MCP tokens do not open the management API, and the admin credentials do not open
the MCP routes. The API has no rule about `Origin`, and its `Host` rule is for
choosing the first password alone: a page on another site cannot call it,
because the credential travels only in the `Authorization` header, which such a
page can neither attach (the preflight is refused) nor read from the UI's local
storage.

### The sign-in routes

The UI uses these; scripts can too. The three that sign in need no credential,
and every answer is `{"error": "..."}` on failure.

| Request | Answers |
|---|---|
| `GET /api/admin/status` | `{"state": "setup" or "ready", "password": bool}` |
| `POST /api/admin/setup` `{"password"}` | 201 `{"token", "expires_at"}`, or 409 once a password or `ADMIN_TOKEN` exists |
| `POST /api/admin/login` `{"password"}` | 200 `{"token", "expires_at"}`; 401 wrong; 429 with `Retry-After` while the address waits; `ADMIN_TOKEN` also works as the password; 500 when the stored password cannot be used, whatever is typed |
| `POST /api/admin/logout` | 204; ends the session that sent it |
| `POST /api/admin/password` `{"current", "new"}` | 200 with a new session; 403 for a wrong current password |

The POST routes take `Content-Type: application/json` only. `docs/command-modes.md`
has the details: limits, the order of the checks, sessions, the throttle and the
command line.

The admin password and the tokens travel in plain HTTP. For access from other hosts, put the
server behind a TLS reverse proxy or a VPN. The UI works behind a proxy that
terminates TLS as it is. A proxy on the same machine that forwards the public
host gets `403 invalid Host header` from the MCP routes until `ALLOWED_HOSTS`
names it (see "Reverse proxy" in the README).

`/mcp` and `/sse` discover the instances their token reaches with
`list_instances`; database tool calls
must supply `instance`. `/db/ID/mcp` and `/db/ID/sse` bind a single instance and
reject any supplied instance argument. Legacy SSE messages use `/message` or
`/db/ID/message`. Changing the UI default never reroutes gateway calls.
Clients that take only an address carry the MCP token in the path, in front
of any of these routes: `/t/TOKEN/mcp` or `/t/TOKEN/db/ID/mcp`. The prefix
opens MCP only, never the UI or `/api/...`.

`sql-mcp stdio --data-dir ./data --instance ID` selects a persisted instance;
omitting `--instance` uses the saved default when no static DSN is configured.
The default `data/instances.sqlite`, when present, is discovered on startup.
An explicit DSN or instance takes precedence over the saved default.

Environment/CLI databases are displayed as external and cannot be edited through
the UI; they override persisted records with the same ID without overwriting them.
SQLite management stores persist independently of business databases. Back up the
data directory securely; DSNs are protected by filesystem permissions, not encrypted.
The API returns no saved password, but it can send one elsewhere; see
[Editing a saved connection](#editing-a-saved-connection).

Tokens are shown only at creation and stored as digests. Next to a new token,
the UI lists the addresses that carry it in the path, built from the address the
browser uses: `/t/TOKEN/mcp` for the gateway and `/t/TOKEN/db/ID/mcp` for each
instance the token reaches, each with a copy button. A switch turns them into
`/sse` addresses for clients that only speak SSE, and a client config in the
`mcpServers` format names one server per instance (`sql-ID`), or the gateway
(`sql`) when there is no instance.

A new token reaches every instance, including ones added later, unless
**Only the instances chosen here** limits it to the instances picked in the
list; the API takes them as `instances` in `POST /api/tokens`. The token list
tags what each token reaches. A limited token's `list_instances` shows its
instances alone, its calls on other instances fail as for a missing instance,
and the fixed routes of other instances answer 404. Deleting an instance
removes it from every token, and an instance added later in the UI or the API
under the same ID is not theirs; **No instances** marks a token whose instances
were all deleted. Nothing clears the grants to environment instances: they
survive the variable's removal and apply again when it comes back, unless an
instance was created under that ID meanwhile. A variable that comes back
pointing at another database is reached by those tokens, so revoke them first,
and an environment instance hides a stored one with the same ID, which makes
tokens limited to that ID reach the environment's database.

Execute-disabled tokens cannot call `execute`; database account privileges
remain the real read/write boundary. Revocation applies to later calls on existing sessions, including SSE.
Revoking the last token does not restore anonymous access. AUTH_TOKEN remains a
legacy execute-enabled credential. Stdio has no HTTP-token requirement.

Table groups are naming heuristics, not proof of native partitions or identical
schemas. Expand a group to choose a real object for schema inspection. Pagination
cursors are invalidated by changes to matching metadata or filter options.
PostgreSQL table descriptions read the system catalogs with the instance's own
role. They do not require `SELECT` on the table data: `information_schema.columns`
filters by data privileges and can hide columns that the catalog exposes normally.
Domain NOT NULL constraints are preserved and generated expressions are not
reported as defaults. No privileges are granted and no business rows are read. Metadata failures use
fixed diagnostic messages rather than returning raw database errors.

The opt-in PostgreSQL HTTP acceptance test uses a disposable cluster only. Create
it with `initdb -U verifier`, load
`cmd/sql-mcp/testdata/postgres_metadata.sql` into its `postgres` database and run
`SQLX_TEST_PG_SOCKET=/path/to/private/socket go test ./cmd/sql-mcp -run TestManagedPostgresListDescribe`.
It compares owner, reader, column-granted and no-data-access roles through the
same typed list/describe requests the UI sends.

### Editing a saved connection

**Edit** in the UI shows a saved connection without its secrets, and saves a
changed one without asking for them again. Scripts can do the same with these
routes of the instance API:

| Request | Result |
|---|---|
| `GET /api/instances/{id}/connection` | Returns the redacted `dsn` and a boolean `has_secret` indicating whether any credentials were removed. Returns 422 if the server cannot safely display the DSN. |
| `PATCH /api/instances/{id}` | Omit `dsn` to change only `name` or `memo`. Send a nonempty `dsn` with `keep_secrets: true` to reuse saved credentials. Without that flag, a nonempty `dsn` replaces the entire connection. |
| `POST /api/instances/{id}/connection/test` | Send `dsn` to test an edit using the same merge rules. Returns `ok`, `latency_ms` and, on failure, `error`. Neither the connection nor its recorded status changes. |

For example, to change the port without retyping the password, edit the port
in the returned `dsn` and send the resulting connection in the PATCH body:

```json
{"dsn":"postgres://alice@db.example:6432/app?sslmode=require","keep_secrets":true}
```

- Enter a new password once, either in the URL's user information or as a
  `password`, `passwd`, `pass` or `pwd` parameter. The edit API writes a new
  query password where the driver expects it (in user information for MySQL,
  `password` for the other network drivers). Conflicting or malformed password
  replacements return 400 without changing the saved connection.
- The server restores each other [credential parameter](command-modes.md#secret-handling)
  unless the edit supplies a nonempty value for it. SQL Server's `change password`
  option is separate from the login password. Empty placeholders do not
  override saved values.
- Query parameters, including password aliases, carry over only within the
  same driver family. The password in the URL's user information carries
  across network drivers. SQLite neither supplies nor inherits credentials.

A network DSN with a literal `#` or a `;` in the query cannot be prefilled.
If the server cannot combine two DSNs, it returns 400 and changes nothing.
External instances return 403 on all three routes. The saved-instance test
and both draft tests redact passwords and recognized credential values from
driver errors before returning or recording the result.

**Check the destination before testing.** Changing the host does not disable
password reuse. An admin can send the stored password to another host by
testing an edit or using the connection after saving it. Protect admin
credentials accordingly. To remove a saved password, send a complete `dsn`
without `keep_secrets`; the UI has no option to clear it.

## Verification (2026-11-02)

All six module branches were reviewed and assembled. Validation passed:

- `go test -race ./...` across all Go packages.
- Docker integration acceptance: command modes, persisted instance lifecycle,
  explicit multi-instance routing, token permissions, metadata pagination/grouping.
- Chromium integration: actual embedded assets and actual management backend,
  instance CRUD/test/default, schema browsing and token create/revoke, with browser
  outbound network blocked. The module-only UI test's API mocks were not used here.
- Production Docker image build for the local linux/arm64 platform.

Other database engines retain existing drivers but were not live-tested in this
integration run; real database acceptance used SQLite. Cross-platform release
recipes are provided but this run did not execute every target architecture.
