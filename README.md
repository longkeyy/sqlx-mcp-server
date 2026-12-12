# SQL MCP Server

[![CI](https://github.com/longkeyy/sqlx-mcp-server/actions/workflows/ci.yml/badge.svg)](https://github.com/longkeyy/sqlx-mcp-server/actions/workflows/ci.yml)

A Model Context Protocol (MCP) server that exposes SQL databases as MCP tools. It supports MySQL-compatible, PostgreSQL-compatible, SQLite, SQL Server, and ClickHouse databases, with Streamable HTTP and stdio transports, and legacy SSE for older clients.

The SQLite driver is `modernc.org/sqlite`, so SQLite builds can run with `CGO_ENABLED=0` for simpler cross-compilation and container builds.

## Features

- Query SQL databases through MCP tools.
- Embedded React + Ant Design administration UI: instance CRUD, connection tests, default selection, metadata browsing, and token management, behind an admin password. No SQL editor.
- Persistent instance/token stores, per-call token revocation checks, optional execute permission, and tokens limited to chosen instances.
- Paginated object discovery with rule-based grouping of suspected shard tables.
- Supports MySQL, MariaDB, Percona, TiDB, OceanBase, Apache Doris, StarRocks, PostgreSQL, CockroachDB, Greenplum, openGauss, MogDB, SQLite, SQL Server, and ClickHouse DSNs.
- Provides `query`, `execute`, `list_objects`, and `describe_object` tools.
- Supports Streamable HTTP at `/mcp`, in the 2026-07-28 protocol (no handshake) and in the handshake versions 2024-11-05 to 2025-11-25.
- Keeps SSE at `/sse` plus `/message` for older clients. The MCP specification deprecated HTTP+SSE in 2025-03-26, and its 2026-07-28 version lists only stdio and Streamable HTTP.
- Supports multiple databases in one process with routes such as `/db/reporting/mcp`.
- Docker-friendly environment variable configuration.
- Per-database `database/sql` connection pools.
- Pure-Go SQLite support for CGO-free builds.

## Quick Start

Build from source (Go 1.26+ and Node 22.22+):

```bash
make build
./dist/sql-mcp serve --listen 127.0.0.1:8088 --data-dir ./data
```

Open **http://127.0.0.1:8088/** to add database instances. The first visit asks you
to choose an admin password; `serve` keeps only a hash of it in
`./data/admin-password.hash`, and later visits ask for it to sign in (see
[Authentication](#authentication)). New connections default
to SQLite in-memory mode, ready to test without additional fields. Select a database type
to fill host, default port, credentials, and database name, or paste a complete
DSN to populate the form. The plaintext DSN updates automatically as fields change.
Test a connection before saving, and select common advanced parameters such as
PostgreSQL `sslmode` from single-choice options. Custom parameters use
`key=value&key2=value2`; encode reserved characters within values. SQLite uses a server file path or an in-memory database
instead of network fields. Leave the display name empty to generate one; this
does not generate or create a database name. **Edit** fills the form with the
saved connection minus its password and other secrets. A secret left blank
keeps its saved value, even when you change the host or the database type (see
[Security Notes](#security-notes)). No database needs to be
configured before starting. UI assets are embedded in the binary: Node, a static
asset directory, and internet access are not needed at runtime.

- `/mcp`: multi-instance Streamable HTTP gateway.
- `/db/INSTANCE_ID/mcp`: fixed-instance endpoint.
- `/healthz`: liveness, including when no database is available.

Run stdio with an explicit DSN:

```bash
./dist/sql-mcp stdio --dsn sqlite:///tmp/example.db
```

Or use a persisted instance without running the HTTP service:

```bash
./dist/sql-mcp stdio --data-dir ./data --instance reporting
```

Omit `--instance` to use the saved default when no static DSN is configured.
The default `data/instances.sqlite`, when present, is discovered automatically.
No subcommand defaults to stdio. Explicit `stdio` ignores `LISTEN`; legacy
`--listen`/`LISTEN` startup remains supported with a migration notice.

A stdio client keeps stdin open while it waits for replies. When stdin ends, the
server cancels the tool calls still running and exits; each of them answers with
an error (`context canceled`) instead of its result. A script that pipes in a
fixed list of requests must keep stdin open until the replies have arrived.

`make release` builds embedded-UI binaries for the configured target platforms.
See [management and build details](docs/management-ui.md).

## Docker

Build and run the current source (pushing Git does not publish a Docker Hub image):

```bash
docker build -t sqlx-mcp:local .
mkdir -p data
docker run --rm -p 127.0.0.1:8088:8088 \
  -v "$PWD/data:/app/data" \
  -e DB_URL= \
  sqlx-mcp:local serve --listen :8088 --data-dir /app/data
```

Alternatively, run the published Docker Hub image (features depend on its release):

```bash
mkdir -p data
docker run --rm -p 8088:8088 \
  -e DB_URL=sqlite:///app/data/sql-mcp.db \
  -e DB_NAME=sql-mcp \
  -e LISTEN=:8088 \
  -v "$PWD/data:/app/data" \
  longkeyy/sqlx-mcp-server:latest
```

The Dockerfile supports multi-architecture images for `linux/amd64` and `linux/arm64`.

Start the default Docker Compose service:

```bash
mkdir -p data
docker compose up -d
```

By default, `docker-compose.yml` maps:

```text
http://localhost:8088/mcp
```

The compose file defaults `DB_URL` to `sqlite:///app/data/sql-mcp.db` and mounts `./data` to `/app/data`, so the database survives container restarts.

The first visit to the UI chooses the admin password, unless `ADMIN_TOKEN` is set. Compose publishes the port on every interface of the host, and whoever opens the page first chooses the password: put `ADMIN_TOKEN` (at least 16 visible ASCII characters) in `.env` before the first start, or open the page yourself at once. To forget the password and choose another one:

```bash
docker compose exec sql-mcp /app/sql-mcp admin reset-password --data-dir /app/data
```

To use another database, export `DB_URL` before starting Compose or put it in `.env`:

```bash
DB_URL=postgres://user:pass@host:5432/app docker compose up -d
```

Set `DB_URL=` explicitly (empty value) to drop the SQLite default and serve only `DB_{ID}_URL` databases. Compose still forwards the legacy `DATABASE_URL`, `INSTANCE_NAME`, and `DEFAULT_DATABASE` variables to their current names.

Compose always forwards `DB_NAME=sql-mcp`. It names the default database when only one `DB_{ID}_URL` database is served, or when `DEFAULT_DB` is set. With several databases and no `DEFAULT_DB`, startup warns that `DB_NAME` was not applied; set `DEFAULT_DB` or `DB_{ID}_NAME` to silence it.

Publish a multi-architecture image:

```bash
docker buildx build \
  --platform linux/amd64,linux/arm64 \
  -t longkeyy/sqlx-mcp-server:latest \
  --push .
```

## Configuration

Configuration can be provided by command-line flags, environment variables, or a `.env` file.

CLI flags have priority over environment variables.

For local development, start from the example file:

```bash
cp .env.example .env
```

| Option | Environment | Default | Description |
| --- | --- | --- | --- |
| `--dsn` | `DB_URL` | none | Default database URL-style DSN. |
| `--name` | `DB_NAME` | generated | MCP server display/logging name; also names the selected default database when `DB_URL` is absent. |
| none | `DB_MEMO` | empty | Short purpose note included in MCP tool descriptions. |
| `--listen` | `LISTEN` | `127.0.0.1:8088` in `serve` | Network address; explicit `stdio` never opens a listener. |
| `--auth-token` | `AUTH_TOKEN` | empty | Legacy execute-enabled MCP token; persisted token policy still applies when empty. |
| `--admin-token` | `ADMIN_TOKEN` | none | Static management credential for scripts and containers: at least 16 visible ASCII characters, other than `AUTH_TOKEN`. While it is set, nobody is invited to choose an admin password. When empty, the password chosen in the UI protects the management API. See [Authentication](#authentication). |
| `--allowed-hosts` | `ALLOWED_HOSTS` | empty | `Host` header values, comma-separated, that the MCP routes of `serve` accept besides loopback names. See [Reverse proxy](#reverse-proxy). |
| `--data-dir` | `DATA_DIR` | `data` in `serve` | Persistent management stores and the hash of the admin password. |
| `--instance` | none | saved/static default | Explicit stdio instance ID. |

Named database instances use the same pattern: `DB_{ID}_URL`, optional `DB_{ID}_NAME`, and optional `DB_{ID}_MEMO`.

The `{ID}` token is matched case-insensitively across all `DB_{ID}_*` keys, so `DB_APP_URL` pairs with `DB_app_NAME` and `DB_aPp_MAX_OPEN_CONNS`. Two spellings of one id are the same setting: equal values are accepted with a warning, and different values fail startup.

A `DB_{ID}_URL` (or `DATABASE_{ID}_URL`) set to an `http://` or `https://` address is not a database URL, so it is skipped with a warning instead of failing the process. This keeps API or health-check variables that share the prefix from breaking the databases that are configured. The global `DB_URL` is not filtered: an http(s) value there fails startup like any other unsupported scheme.

### Legacy environment variable names

Variables from releases before the `DB_*` rename are still accepted, so an existing deployment does not silently lose a database after an upgrade. Every use logs a deprecation warning on stderr.

| Deprecated | Current |
| --- | --- |
| `DATABASE_URL` | `DB_URL` |
| `DATABASE_{ID}_URL` | `DB_{ID}_URL` |
| `DATABASE_{ID}_NAME`, `DATABASE_{ID}_MEMO` | `DB_{ID}_NAME`, `DB_{ID}_MEMO` |
| `DATABASE_MAX_OPEN_CONNS`, `DATABASE_MAX_IDLE_CONNS` | `DB_MAX_OPEN_CONNS`, `DB_MAX_IDLE_CONNS` |
| `DATABASE_{ID}_MAX_OPEN_CONNS`, `DATABASE_{ID}_MAX_IDLE_CONNS` | `DB_{ID}_MAX_OPEN_CONNS`, `DB_{ID}_MAX_IDLE_CONNS` |
| `INSTANCE_NAME` | `DB_NAME` |
| `DEFAULT_DATABASE` | `DEFAULT_DB` |

Only the deprecated name set: it is used, with a warning. Both set to the same value: the current name is used, with a warning. Both set to different values: startup fails with an error naming both keys; DSNs are never printed. `INSTANCE_NAME` is the exception and still wins over `DB_NAME` for compatibility, with a warning. Per-database display settings (`*_NAME`, `*_MEMO`) prefer the current key on a conflict and warn.

Per-database settings are also matched to their `*_URL` key by id regardless of case. A setting for an id that has no URL is ignored with a warning instead of silently doing nothing. `DB_DEFAULT_MAX_*` configures the default database; `DB_DEFAULT_NAME` and `DB_DEFAULT_MEMO` are not used and warn, because the default database's name and memo come from `DB_NAME` and `DB_MEMO`.

Warnings are written to stderr, so stdio output stays valid JSON-RPC.

### DSN Formats

```text
mysql://user:pass@host:3306/dbname
mariadb://user:pass@host:3306/dbname
percona://user:pass@host:3306/dbname
tidb://user:pass@host:4000/dbname
oceanbase://user:pass@host:3306/dbname
doris://user:pass@host:9030/dbname
starrocks://user:pass@host:9030/dbname
postgres://user:pass@host:5432/dbname
postgresql://user:pass@host:5432/dbname
cockroach://user:pass@host:26257/dbname
greenplum://user:pass@host:5432/dbname
opengauss://user:pass@host:5432/dbname
mogdb://user:pass@host:5432/dbname
sqlite:///path/to/db.sqlite
sqlserver://user:pass@host:1433/dbname
clickhouse://user:pass@host:9000/dbname
```

MySQL-compatible databases reuse the MySQL Go driver internally while keeping their own dialect names in tool descriptions and results. PostgreSQL-compatible databases reuse the PostgreSQL driver in the same way. ClickHouse uses the official ClickHouse Go driver.

DSNs are never logged in clear text: the startup log masks the password and any credential query parameter (`password`, `token`, `secret`, and similar), and startup errors are scrubbed of the DSN, its password, and those values before they are printed.

## Multi-Database Routing

Use `DB_{ID}_URL` variables to expose multiple databases from one process:

```env
DB_APP_URL=sqlite:///app/data/app.db
DB_APP_NAME=app-db
DB_APP_MEMO=Primary application database
DB_REPORTING_URL=postgres://user:pass@host:5432/reporting
DB_REPORTING_NAME=reporting-db
DB_REPORTING_MEMO=Analytics and BI replica
DB_EVENTS_URL=clickhouse://user:pass@clickhouse:9000/events
DB_OB_URL=oceanbase://user:pass@oceanbase:3306/app
DB_ROACH_URL=cockroach://user:pass@roach:26257/app
DEFAULT_DB=APP
```

The `{ID}` part becomes the lowercase route id. For example, `DB_REPORTING_URL` becomes `reporting`. Id matching is case-insensitive, so `DB_reporting_MEMO` applies to the same database.

Routes:

```text
/mcp                    -> multi-instance gateway, Streamable HTTP
/db/app/mcp             -> app database, Streamable HTTP
/db/reporting/mcp       -> reporting database, Streamable HTTP

/sse                    -> multi-instance gateway, legacy SSE stream
/message                -> multi-instance gateway, legacy SSE message endpoint
/db/app/sse             -> app database, legacy SSE stream
/db/app/message         -> app database, legacy SSE message endpoint
```

Every MCP route is also served under `/t/<token>/`, for clients that take only
an address: `/t/<token>/db/app/mcp`. See [MCP tokens](#mcp-tokens).

Use `serve` to expose UI, Streamable HTTP and legacy SSE on the same port. The gateway
provides `list_instances`; `query`, `execute`, `list_objects`, and
`describe_object` require an `instance` argument. Fixed `/db/{id}/...` endpoints
omit that argument and reject it if supplied. Changing the default never
retargets gateway calls.

### Protocol versions

Every Streamable HTTP route, and stdio, answers two generations of the protocol
at the same address. The client chooses by its first request.

- **2026-07-28** has no handshake and no session. Each request carries the
  protocol version, the client's name and its capabilities in `params._meta`,
  and repeats its method in the `Mcp-Method` header, plus the tool name in
  `Mcp-Name` for `tools/call`, next to `MCP-Protocol-Version: 2026-07-28`.
  `server/discover` lists the versions the server speaks. A request whose
  headers disagree with its body is refused with HTTP 400 and the JSON-RPC
  error `-32020`.
- **2024-11-05 to 2025-11-25** start with `initialize`. On Streamable HTTP its
  reply carries an `Mcp-Session-Id` header that the client sends back.

Tokens, the instances a token reaches and `ALLOWED_HOSTS` apply to both in the
same way. A 2026-07-28 request that lists the gateway's tools:

```bash
curl -X POST http://127.0.0.1:8088/mcp \
  -H "Authorization: Bearer $SQL_MCP_AUTH_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -H "MCP-Protocol-Version: 2026-07-28" \
  -H "Mcp-Method: tools/list" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"curl","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}'
```

The legacy SSE routes work as before: the client opens the stream and posts to
the URL its `endpoint` event names.

Every MCP route refuses a request body larger than 4 MiB with HTTP 413. Earlier
versions set no limit, so a statement longer than that, such as an `INSERT` with
all its data inline, has to be split.

UI-created instances persist in the data directory. CLI/environment instances
are shown as external and cannot be edited through the UI.

Optional display names and memos:

```env
DB_APP_NAME=app-db
DB_APP_MEMO=Primary application database
DB_REPORTING_NAME=reporting-db
DB_REPORTING_MEMO=Analytics and BI replica
```

`DB_MEMO` and `DB_{ID}_MEMO` appear in gateway `list_instances` results so agents can distinguish instances. Fixed `/db/{id}/...` endpoints and stdio also put the memo in every tool description, next to the instance ID, database name and dialect. Memos are quoted, collapsed to one line, stripped of control characters, and capped at 200 characters; changes produce a warning.

If `DB_URL` is not set, the default database is one of the named databases, so `DB_NAME` and `DB_MEMO` also name and describe it. They apply when `DEFAULT_DB` selects the database, or when it is the only configured database. `DB_{ID}_NAME` and `DB_{ID}_MEMO` always win over them. When several databases are configured without `DEFAULT_DB`, nothing says which one the global values describe, so they are not applied and a warning asks for `DEFAULT_DB` or the per-id keys.

If `DEFAULT_DB` is not set, `DB_URL` is used as the default when present. Otherwise, the first configured database id in sorted order is used; when more than one database is configured this logs a warning naming the chosen id.

## Connection Pool Settings

Each configured database has its own `database/sql` connection pool.

Global defaults:

```env
DB_MAX_OPEN_CONNS=25
DB_MAX_IDLE_CONNS=1
```

Per-database overrides:

```env
DB_APP_MAX_OPEN_CONNS=10
DB_APP_MAX_IDLE_CONNS=1
```

The default database from `DB_URL` uses the id `default`, so `DB_DEFAULT_MAX_OPEN_CONNS` and `DB_DEFAULT_MAX_IDLE_CONNS` override its pool.

Limits resolve as per-database key, then global key, then built-in default. Startup fails if a database's effective idle limit exceeds its effective open limit, and the error names the key, or the built-in default, that supplied each limit:

```text
database "app": max idle connections 40 (DB_APP_MAX_IDLE_CONNS) exceeds max open connections 10 (DB_MAX_OPEN_CONNS)
```

The default idle connection count is intentionally low because MCP SQL access is often low-frequency.

## Authentication

`serve` uses two kinds of credentials, and neither opens the other's routes:

- The **admin password**, or `ADMIN_TOKEN`, protects the management API
  (`/api/...`), which the UI uses.
- **MCP tokens** protect the MCP routes (`/mcp`, `/sse`, `/message`, `/db/...`,
  and the same routes under `/t/<token>/`).

`/healthz` and the UI's static files need no credentials. Direct stdio needs none
either.

### Admin password

The first visit to the UI asks you to choose a password, twice. After that, the
UI asks for it to sign in.

- **Who chooses it.** With no `ADMIN_TOKEN` and no password yet, the first
  visitor chooses the password, from any address. Open the page yourself right
  after the first start. Where other people can reach the port (Docker
  publishes it on every interface, and so does a listen address such as
  `0.0.0.0:8088`), set `ADMIN_TOKEN` first: until a password exists, whoever
  arrives first controls the server, and can create MCP tokens and run SQL
  through them. `serve` warns at startup when no password is set and the
  listener is not on a loopback address.
- **What it may be.** 10 to 256 characters, and not `AUTH_TOKEN`. Spaces and
  every Unicode character count as typed: nothing is trimmed or normalized.
- **Which address.** Choosing the first password needs the page to be opened by
  `localhost`, an IP address or a name listed in `ALLOWED_HOSTS`; any other
  `Host` gets 403. That keeps a web page on another site, which can point its
  own domain at your machine, from choosing the password for the visitor. On a
  first visit by a name such as `http://nas.lan:8088`, open the page by IP
  address instead, or add the name to `ALLOWED_HOSTS`. Once a password exists,
  nothing about the address is checked.
- **Storage.** `<data-dir>/admin-password.hash` holds one line, the argon2id
  hash of the password (64 MiB, 3 passes, 2 lanes) with its salt, mode `0600`.
  The password itself is never stored or logged. The file is read when a request
  needs it, so a change made from outside, as `admin reset-password` makes, takes
  effect at once.
- **Sessions.** Signing in swaps the password for a session token that is valid
  for 24 hours. The UI keeps it in the browser's local storage and sends it as
  `Authorization: Bearer`. The server keeps only a digest of it, in memory, so a
  restart ends every session and the UI asks for the password again. At most 100
  sessions are live; the oldest goes first. Changing the password, or replacing
  or removing the file from outside, ends every session.
- **Guessing.** After 5 wrong passwords from one address, each further wrong
  password makes that address wait: 1 second, doubling up to 5 minutes (the
  answer is 429 with `Retry-After`). The address is the one the connection comes
  from, and `X-Forwarded-For` is never read, so clients behind one NAT, Docker
  Desktop or a reverse proxy on the same machine share one allowance.
  Restarting the server clears it. Checking a password takes a moment and
  64 MiB, one at a time; a burst beyond a short queue is turned away with 503.
  Go gives freed memory back slowly, so a server that has checked a password
  can stay near 200 MiB: give a container 256 MiB or more.
- **Change it** with the **Change password** icon in the header of the UI. It
  asks for the current password, and ends every other session.
- **Forgot it, or want another:** run the command on the host of the server,
  with its data directory. It works while the server runs, and signs everyone
  out:

  ```bash
  sql-mcp admin reset-password --data-dir ./data
  ```

  This forgets the password, and the next visit to the UI chooses a new one. As
  before, the first visitor chooses it. To pick the new password yourself, so
  that no window stays open, give it on standard input (one line, which a
  pipe keeps out of the process list):

  ```bash
  printf '%s\n' "$NEW_PASSWORD" | sql-mcp admin reset-password --password-stdin --data-dir ./data
  ```

  In the container, add `-T` to `docker compose exec` when the password comes
  from a pipe. The command never creates the data directory, and prints the
  path of the file it changed, so a mistyped `--data-dir` does not pass for a
  success. Run it as the user the server runs as: the file is private to
  whoever makes it, so one made with `sudo` by another user is a file the
  server cannot read.

### ADMIN_TOKEN

For scripts and containers, set `ADMIN_TOKEN`, or `--admin-token`, which other
users of the host can see in the process list. It must be at least 16 visible
ASCII characters, without spaces, and differ from `AUTH_TOKEN`.

It is a credential for every `/api/...` call, and it can be typed into the
sign-in form in place of the password. While it is set, nobody is invited to
choose a password, and the first-visit form does not appear. A password chosen
earlier keeps working beside it, and ends no sessions by itself. Other clients
send either credential in a header; the API does not accept `?token=`:

```bash
curl -H "Authorization: Bearer $ADMIN_TOKEN" http://127.0.0.1:8088/api/instances
```

**Upgrading from a version that generated `admin-token`:** that file is no
longer read, and the token in it opens nothing. The first visit to the UI
chooses a password (set `ADMIN_TOKEN` before that where others can reach the
port), and `serve` logs the name of the leftover file until you delete it.
Scripts that sent the old token must send `ADMIN_TOKEN` or a session token
instead. A browser that still holds the old token is asked to sign in again.

### MCP tokens

Create tokens in the UI at `/tokens`. Tokens are displayed only at creation and
stored as digests. With a new token, the UI lists ready-to-paste addresses that
carry it, for the gateway and for each instance the token reaches, and a client
config with one server per instance, or the gateway when there is no instance.
`allow_execute=false` blocks the `execute` tool; database
account permissions remain the SQL privilege boundary. Credentials and permissions
are checked on every tool call, including existing SSE sessions after revocation.

A token reaches every instance, including instances added later, unless you
limit it. In the UI, choose **Only the instances chosen here** when you create
it; through the API, list the instances in `instances`:

```bash
curl -H "Authorization: Bearer $ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"name":"reports","instances":["reporting"]}' http://127.0.0.1:8088/api/tokens
```

`POST /api/tokens` takes `name`, `allow_execute` and `instances`. Leave
`instances` out, or send `null`, for a token that reaches every instance. A list
must name instances that exist and must not be empty or hold a blank ID, or the
request fails with 400. Any other field fails with 400 as well, so a misspelled
`instances` cannot become a token for every instance; earlier versions ignored
fields they did not know, so drop any extra ones your scripts send. If a listed
instance is deleted or created again while the token is being created, the
request answers 409 and stores nothing; send it again. `GET /api/tokens` and the
response to `POST` show what a token reaches in `all_instances` (true for every
instance) and `instances` (the IDs; empty when `all_instances` is true).

A limited token reaches its instances and no other:

- `list_instances` lists its instances alone.
- A gateway call that names another instance fails with the same error as a
  call that names an instance that does not exist.
- The fixed routes of another instance, `/db/<id>/...` with or without
  `/t/<token>/`, answer 404, as for an instance that does not exist.

`AUTH_TOKEN` reaches every instance. The instances are set when the token is
created; to change them, create a new token and revoke the old one.

Grants follow the instance ID: editing an instance's name, notes or connection
string keeps them. Deleting an instance removes it from every token, and an
instance created later through the UI or the API under the same ID is reached by
no limited token until you create one for it. A token whose instances were all
deleted reaches none, and the UI marks it **No instances**; it never falls back
to every instance.

Instances from the environment (`DB_<ID>_URL`) can be chosen too, but nothing
clears their grants, because the environment is not the instance store:

- Removing the variable leaves the grants in place. Tokens reach the instance
  again when it comes back under the same ID, unless an instance was created
  under that ID through the UI or the API in the meantime, which clears them.
- A variable that comes back pointing at another database is reached by the
  tokens limited to that ID. To move an ID to another database, revoke those
  tokens and create new ones.
- An environment instance hides a stored instance with the same ID. Tokens
  limited to that ID reach the environment's database, not the stored one.

The limit applies to MCP routes. The management API, the UI's schema browser
included, shows every instance to whoever is signed in to the UI or holds `ADMIN_TOKEN`.

A fresh store with no tokens or `AUTH_TOKEN` allows anonymous MCP access. Once
tokens have been created, revoking the last token does not reopen anonymous access.

Alternatively, set the legacy execute-enabled `AUTH_TOKEN`:

```env
AUTH_TOKEN=change-me
LISTEN=127.0.0.1:8088
```

A client presents the token in one of three ways:

- **In the path**, for clients that take only an address. Put `/t/<token>` in
  front of any MCP route, `/message` included:

  ```text
  http://127.0.0.1:8088/t/change-me/mcp
  http://127.0.0.1:8088/t/change-me/sse
  http://127.0.0.1:8088/t/change-me/db/app/mcp
  http://127.0.0.1:8088/t/change-me/db/app/sse
  ```

  Only the token in the path counts; a header or `?token=` does not make up for
  a wrong one. There is nothing but MCP under `/t/<token>/`: the address opens
  neither the UI nor `/api/...`. An SSE stream opened this way names its
  message endpoint under the same prefix. Tokens created in the UI hold only
  letters, digits and `_`. Percent-encode a legacy `AUTH_TOKEN` that contains
  `/`, `?`, `#`, `%`, spaces or other reserved characters.
- **In a header**: `Authorization: Bearer change-me`. The token stays out of the
  address, so use this form when the client lets you set headers.
- **In the query**: `http://127.0.0.1:8088/mcp?token=change-me`. It remains for
  existing configurations; prefer the path form for new ones.

An address that carries a token is as secret as the token:

- Whoever has the address can call the tools the token allows, on the
  instances it reaches; limit each token to the instances its client needs. If
  it leaks, revoke the token in the UI and create a new one.
- `serve` speaks plain HTTP. For access from other hosts, put it behind a TLS
  reverse proxy (HTTPS) or a VPN.
- `serve` does not log the path or query of an MCP request, but reverse proxies,
  APM agents and access logs usually record them in full. Redact `/t/*` paths and `token=` values
  there.
- Addresses also end up in client configuration files and shell history; keep
  those private.

### Reverse proxy

The UI and `/api/...` work behind a proxy that terminates TLS as they are: the
management API looks at neither the `Origin` nor the `Host` of a request, except
the one that chooses the first admin password (see
[Admin password](#admin-password)), so the scheme and name the browser used do
not matter. What keeps a page on another site out of it is that it accepts a
credential, the admin token or a session token, only in an `Authorization`
header, never in a cookie or the query. Such a page cannot attach that header
(the browser's preflight is refused), and cannot read the session token the UI
keeps for its own address.

Sign in in the UI, not in the proxy. If the proxy signs the browser
in by its own means (SSO, basic auth, a cookie) and adds the `Authorization`
header itself, a page on another site can make the browser send requests that
the proxy then authorizes, and the API has no `Origin` rule left to tell them
from the UI's own.

The MCP routes (`/mcp`, `/sse`, `/message`, `/db/...`, and the same routes under
`/t/<token>/`) do check the `Host`, as a defence against DNS rebinding: a web
page can point its own domain at `127.0.0.1` and so send a visitor's browser to
a server on their machine, but the `Host` it sends names that domain.

- Without `ALLOWED_HOSTS`, a request that reaches `serve` on a loopback
  address must carry a loopback `Host` (`localhost`, `127.0.0.1`, `[::1]`);
  any other gets `403 Forbidden: invalid Host header "..."`. A request that
  arrives on another address, such as a container's, is not checked.
- With `ALLOWED_HOSTS`, every request needs a loopback `Host` or a listed
  one, whatever address it arrives on. Name every host your clients use,
  an IP address included.

A proxy on the same machine connects to `serve` on a loopback address, so it has
two ways through: send the upstream address as the `Host`, which is loopback
(nginx does this for `proxy_pass http://127.0.0.1:8088;` unless told otherwise;
through a named `upstream` block it sends the block's name instead), or forward
the public `Host` and name it in `ALLOWED_HOSTS`.

`ALLOWED_HOSTS` is a comma-separated list of host names or IP addresses, each
with an optional port. An entry without a port matches that host on any port;
one with a port, such as `mcp.example.com:8443` or `[2001:db8::1]:8088`,
matches only that port, but a `Host` without a port, which is what browsers
send for the default ports, also matches an entry for port 80 or 443. Case is
ignored. An entry with a scheme, a path, credentials, a wildcard or a space
stops `serve` with a configuration error that does not repeat the value.
`/healthz`, `/api/...` and the UI do not check the `Host`.

nginx on the same machine needs no setting of its own:

```nginx
server {
    listen 443 ssl;
    server_name mcp.example.com;
    # ssl_certificate and ssl_certificate_key go here.

    location / {
        proxy_pass http://127.0.0.1:8088;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_buffering off;    # streamed replies and SSE
        proxy_read_timeout 1h;  # long-lived GET streams
    }
}
```

To have `serve` check the public host as well, forward it and name it:

```nginx
        proxy_set_header Host $host;
```

```env
ALLOWED_HOSTS=mcp.example.com
```

`$host` leaves the port out, which matches an entry without a port and one for
port 80 or 443. For an entry with another port, such as `mcp.example.com:8443`,
forward `$http_host` instead, which keeps it.

**Upgrading:** earlier versions did not check the `Host` of MCP requests. After
an upgrade, a proxy on the same machine that forwards the public `Host` gets
`403 invalid Host header` from the MCP routes until `ALLOWED_HOSTS` names that
host, or until the proxy sends the upstream address as the `Host`. Request
bodies over 4 MiB, which earlier versions accepted, now get 413. The management
API no longer refuses a browser write whose `Origin` does not match the `Host`;
that rule also refused the UI's own writes behind a TLS-terminating proxy.

### Client Examples

Codex:

```toml
[mcp_servers.sql-mcp]
url = "http://127.0.0.1:8088/mcp"
bearer_token_env_var = "SQL_MCP_AUTH_TOKEN"
```

Claude Code:

```bash
claude mcp add --transport http sql-mcp http://127.0.0.1:8088/mcp \
  --header "Authorization: Bearer ${SQL_MCP_AUTH_TOKEN}"
```

opencode:

```json
{
  "mcp": {
    "sql-mcp": {
      "type": "remote",
      "url": "http://127.0.0.1:8088/mcp",
      "oauth": false,
      "headers": {
        "Authorization": "Bearer {env:SQL_MCP_AUTH_TOKEN}"
      }
    }
  }
}
```

A client that takes only an address, in the common `mcpServers` format (key
names vary between clients):

```json
{
  "mcpServers": {
    "sql-app": {
      "type": "http",
      "url": "http://127.0.0.1:8088/t/change-me/db/app/mcp"
    }
  }
}
```

Clients that support only the legacy SSE transport use
`http://127.0.0.1:8088/t/change-me/db/app/sse` instead. Prefer Streamable HTTP
wherever the client has it.

## MCP Tools

Gateway calls require `instance` for all database tools below. Fixed-instance
endpoints omit it. `list_instances()` is available only on the gateway and returns
the IDs, names, memos and `dialect` of the instances the caller's token reaches,
without credentials; MySQL- and
PostgreSQL-derived engines also report `compatible_with` (`"MySQL"` or
`"PostgreSQL"`). Gateway `query` and `execute` descriptions tell the model to
write SQL in the dialect `list_instances` reports for the target instance.

On fixed-instance endpoints and stdio, every tool description ends with the bound
database so the model writes SQL for the right dialect, for example
`Current database instance: sales; database: shop (PostgreSQL). Instance memo: "orders".`
MySQL- and PostgreSQL-derived engines name their family, such as
`(Apache Doris, MySQL-compatible)`. Fixed endpoints rebuild the sentence from the
instance configuration each time tools are listed, without connecting, so they
omit the server version and reflect instance edits; static stdio (no `DATA_DIR`)
connects at startup and includes the version.

### `query`

Executes read-oriented SQL and returns compact JSON with columns and row arrays.

Allowed leading statements include `SELECT`, `WITH`, `EXPLAIN`, `SHOW`, and `DESCRIBE`. Mutating statements are rejected by a guardrail.

Arguments:

| Name | Required | Description |
| --- | --- | --- |
| `sql` | yes | Read-oriented SQL query. |
| `max_rows` | no | Maximum rows to return. Defaults to `1000`. |

### `execute`

Executes write or DDL SQL, including `INSERT`, `UPDATE`, `DELETE`, `CREATE`, `ALTER`, and `DROP`.
Returns `Operation successful.`, followed by `Rows affected: N` when the driver
reports a row count above zero. When `sql` holds several statements, the count
may cover only one of them. On SQLite the count always comes from the call
itself, so a `CREATE INDEX` run after an `INSERT` does not repeat the insert's
count.

Arguments:

| Name | Required | Description |
| --- | --- | --- |
| `sql` | yes | SQL statement to execute. |

### `list_objects`

Lists database objects as structured JSON.

Arguments:

| Name | Required | Description |
| --- | --- | --- |
| `type` | no | `table`, `view`, `procedure`, `function`, or `all`. |
| `pattern` | no | Case-insensitive regex filter. |
| `page_size` | no | Integer 1–1000; default 1000. |
| `cursor` | no | Opaque continuation cursor from the preceding page. |
| `group_shards` | no | Collapse table series that differ only by a numeric, hex, or date suffix; default true. |
| `group_id` | no | Expand a returned group into real members. |

Results include `objects`, `has_more`, and `next_cursor` (empty at the end).
Filtering precedes grouping and pagination. A group needs at least four tables in
one schema that share a base name and differ only by the suffix after an
underscore, optionally led by `p` as in pg_partman and hash partition names:

- `decimal`: 1–4 digits of any width (`t_0`…`t_15`, `user_0000`…`user_1023`,
  `orders_p0`…`orders_p7`), or longer digit runs of one width.
- `hex`: equal-width hex suffixes that mix digits and letters (`h_00`…`h_ff`,
  `s_0`…`s_f`); words such as `beef` and codes such as `de` are not hex.
- `date`: valid calendar suffixes such as `2024_01`, `2024_01_15`,
  `2024_01_15_1400`, `20240115_140000`, `2024w05`, `2024q1`, and `y2006m02`,
  and all-digit `YYYYMM` through `YYYYMMDDHHMMSS` series.

The longest suffix wins, so `log_2024_01_15` belongs to a daily series of `log`.
Group entries include `kind: table_group`, `prefix` (the base name), `rule`,
`name_pattern` with the first and last member (`orders_p{2024_01..2024_12}`),
`member_count`, up to three `examples`, and `group_id`; expansion lists members
in suffix order. These are naming heuristics, not proof of native partitions or
identical schemas. Expand a group before describing a real table. Changed
filters or metadata invalidate cursors.

### `describe_object`

Describes a table, view, procedure, or function.

Arguments:

| Name | Required | Description |
| --- | --- | --- |
| `object_name` | yes | Object name, optionally schema-qualified. |
| `object_type` | no | `table`, `view`, `procedure`, or `function`. |

## Security Notes

The `query` tool includes a read-oriented SQL guardrail, but it is not a complete security boundary. Use database users with the least privileges required for your deployment.

The admin password, or `ADMIN_TOKEN`, protects the management API; `AUTH_TOKEN` and UI-created tokens protect MCP endpoints only. Until the admin password is set, whoever opens the UI first chooses it: set it right after the first start, or set `ADMIN_TOKEN`, wherever others can reach the port. All of them travel over plain HTTP, so reach the server from another host only through TLS (a reverse proxy or a VPN) or on a trusted network.

The management API never shows a saved password or credential parameter, but it can still use them. An edited connection keeps every secret left blank, even when it now points at another host, and testing or using it sends that secret there. Whoever holds the admin password or `ADMIN_TOKEN` can therefore hand a saved database password to a server of their choosing, so guard those like the database passwords. The API can replace a connection with one that has no password; the UI cannot ([details](docs/management-ui.md#editing-a-saved-connection)).

Limit each MCP token to the instances its client needs, so that a leaked token or address exposes those alone.

## Design

SQL MCP Server is designed to expose configured databases through small, explicit MCP tools. Tool responses should contain database facts and structured metadata directly, not hidden prompt-like instructions.

### Runtime Model

The server creates one runtime instance per configured database. Each instance owns:

- A parsed URL-style DSN.
- A dedicated `database/sql` connection pool.
- A database dialect.
- A database-specific MCP server. The multi-instance gateway exposes generic tool schemas and returns names, memos and dialects through `list_instances`; fixed `/db/{id}/...` endpoints describe their bound database in every tool description.

Multi-instance gateways select the target explicitly with the `instance` argument. Fixed-instance paths bind the target and reject overrides. Managed configurations are resolved at operation boundaries; existing calls finish on their original pool.

### Tool Contract

The public tool surface is intentionally small:

- `query` is for read-oriented SQL and returns compact structured result sets.
- `execute` is for writes, DDL, and stored procedure calls.
- `list_objects` lists tables, views, procedures, and functions.
- `describe_object` returns object metadata or definitions.

`describe_object` is used instead of a longer schema-specific name because it reflects the actual behavior across object types. Tables return structural metadata such as columns and indexes. Views, procedures, and functions return definition text when the database exposes it.

### Result Format

Tool results are JSON text. Query results use a compact table shape:

```json
{
  "format": "columnar_rows",
  "columns": ["id", "name", "created_at"],
  "rows": [
    [1, "alice", "2026-05-17T10:00:00Z"],
    [2, "bob", null]
  ],
  "row_count": 2,
  "truncated": false,
  "max_rows": 1000,
  "dialect": "PostgreSQL"
}
```

This preserves column order, represents `null` clearly, and avoids repeating field names for every row.

Object listings use object records:

```json
{
  "instance": "reporting",
  "has_more": false,
  "next_cursor": "",
  "database": "main",
  "dialect": "SQLite",
  "objects": [
    {"type": "table", "name": "prescriptions"},
    {"type": "view", "name": "active_prescriptions"}
  ]
}
```

Object descriptions use semantic JSON. Table descriptions return columns and indexes; other supported object types return definitions when available:

```json
{
  "object": {"type": "table", "schema": "public", "name": "users"},
  "columns": [
    {"name": "id", "type": "integer", "nullable": false, "default": null},
    {"name": "name", "type": "text", "nullable": true, "default": null}
  ],
  "indexes": [
    {"name": "users_pkey", "columns": ["id"], "unique": true}
  ],
  "dialect": "PostgreSQL"
}
```

### Read Query Guard

The `query` tool enforces a read-oriented contract before sending SQL to the database.

The guard:

- Strips or ignores comments before classification.
- Rejects multiple statements.
- Allows read-oriented leading forms such as `SELECT`, `WITH`, `EXPLAIN`, `SHOW`, and `DESCRIBE`.
- Rejects known mutating forms such as `INSERT`, `UPDATE`, `DELETE`, `CREATE`, `ALTER`, `DROP`, `TRUNCATE`, `MERGE`, `CALL`, `EXEC`, `GRANT`, `REVOKE`, and unsafe SQLite pragmas.

This is a guardrail, not a complete sandbox. SQL dialects can expose side effects through functions, extensions, or special statement forms. Production deployments should still use least-privilege database accounts.

### Metadata Lookup

Metadata lookup avoids treating object names as arbitrary SQL fragments.

The preferred behavior is:

- Parse qualified object names into `schema` and `name` where the dialect supports schemas.
- Use parameterized metadata queries wherever the database driver supports them.
- Quote identifiers only when an identifier must appear in identifier position, such as SQLite PRAGMA statements.
- Return schema-qualified object names from `list_objects` for databases that support schemas, and accept those names in `describe_object`.

### LLM Contract

Tool responses should contain explicit fields such as:

- `database`
- `dialect`
- `objects`
- `definition`
- `truncated`

If a client wants an LLM to inspect an object before querying it, that policy belongs in the client or tool description, not as hidden instructions embedded in data responses.

### Code Organization

The project uses a conventional Go binary plus internal package layout:

- `cmd/sql-mcp`: executable entrypoint, transport selection, and driver registration.
- `internal/config`: command-line and environment configuration.
- `internal/dsn`: URL-style DSN parsing and driver mapping.
- `internal/server`: per-database MCP server setup, tool handlers, metadata queries, result encoding, and read-query validation.

- `internal/instances`: persistent management store and instance administration.
- `internal/routing`: dynamic multi-instance and fixed-instance MCP gateways.
- `internal/tokens`: token digests, HTTP authentication, and per-call authorization.
- `internal/adminauth`: the admin password, its sessions and `ADMIN_TOKEN`, which protect the management API.
- `internal/webui`: embedded static assets and SPA handler.
- `web`: React + Ant Design source and frontend build.

## Development

CI (`.github/workflows/ci.yml`) runs these checks on every pull request and every push to `main`. Run them locally before pushing:

```bash
gofmt -l .                                   # must print nothing
go vet ./...
CGO_ENABLED=0 go build ./...                 # release builds disable CGO
go test -race -coverprofile=coverage.out ./...
go tool cover -func=coverage.out | tail -1   # CI requires at least 80%, before rounding
```

The `web` job checks the management UI with Node 24:

```bash
cd web
npm ci
npm test                                     # unit tests in src/*.test.mjs; fails if there are none
npm run build                                # rewrites internal/webui/assets
git status --porcelain -- ../internal/webui/assets   # must print nothing
```

The binary embeds `internal/webui/assets`, so commit the rebuilt bundle together with any change under `web/`.

Changes reach `main` only through pull requests. A repository ruleset blocks merging until the CI `test` and `web` checks pass, and blocks force pushes to `main` and its deletion. No approving review is required, so a single maintainer can merge their own pull requests.

Verify CGO-free SQLite support:

```bash
CGO_ENABLED=0 go test ./...
```

Build for Linux ARM64 (regenerate UI assets first):

```bash
make frontend
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/sql-mcp-linux-arm64 ./cmd/sql-mcp
```

Build all release targets from the Makefile:

```bash
make release
```

## License

This project is licensed under the MIT License. See [LICENSE](LICENSE).
