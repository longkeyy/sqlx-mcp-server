# Command Modes and Server Lifecycle

This document covers the `sql-mcp` commands, flags, exit codes, startup and
shutdown, the routes `serve` exposes, failure behaviour and secret handling.
The MCP tools are described in `docs/design.md`; the management UI and API in
`docs/management-ui.md`.

## Commands

```text
sql-mcp [flags]           stdio by default; legacy HTTP when --listen/LISTEN is set
sql-mcp stdio [flags]     stdio; never opens a listener, ignores --listen and LISTEN
sql-mcp serve [flags]     management UI, API and MCP over HTTP; defaults to 127.0.0.1:8088
sql-mcp help | -h         usage on stdout, exit 0
```

Flags may appear before or after the subcommand. Parsing is pure: no database
is opened, no directory is created, and no listener is bound until `run` has
resolved the configuration.

| Flag | Environment | Meaning |
|---|---|---|
| `--dsn` | `DB_URL` | Default database DSN |
| `--name` | `DB_NAME` | Display name for the default database |
| `--instance` | none | Instance served by stdio |
| `--listen` | `LISTEN` | HTTP bind address for `serve` |
| `--data-dir` | `DATA_DIR` | Directory for the instance and token stores |
| `--auth-token` | `AUTH_TOKEN` | Legacy MCP token with execute permission |
| `--admin-token` | `ADMIN_TOKEN` | Management API token for `serve`: at least 16 visible ASCII characters, other than `AUTH_TOKEN`; empty means `<data-dir>/admin-token` |
| `--allowed-hosts` | `ALLOWED_HOSTS` | `Host` header values the MCP routes of `serve` accept besides loopback names; see [Host header](#host-header) |

Command-line flags win over environment variables. Named databases come from
`DB_{ID}_URL`, `DB_{ID}_NAME` and `DB_{ID}_MEMO`; `DEFAULT_DB` selects the
default id. The management UI lists these environment databases as read-only
"external" instances; instances created in the UI are stored in the data
directory.

When neither `--data-dir` nor `DATA_DIR` is set, every command uses `./data`
if `./data/instances.sqlite` exists, so stdio finds the instances that `serve`
saved. Otherwise `serve` falls back to `./data` and stdio runs without a store.

### Legacy startup

Running without a subcommand and with a non-empty `--listen` (or `LISTEN`)
starts the HTTP server exactly like `serve` and logs:

```text
Notice: starting HTTP without a subcommand is deprecated; use "sql-mcp serve --listen ADDR" instead
```

`serve`, and any command that has a data directory, may start without a
database in the environment. Legacy startup and stdio without a data directory
still require a DSN, so an old deployment that loses its configuration fails
loudly instead of silently serving nothing.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Normal shutdown, `help`, or SIGINT/SIGTERM |
| 1 | Runtime failure: a store cannot be opened, the listen address is unavailable, the stdio instance is unknown or its database unreachable |
| 2 | Invalid command line or environment (unknown command, bad flag, missing DSN where one is required, `DEFAULT_DB` naming no database, data directory is a file, an invalid `ALLOWED_HOSTS` entry) |

Configuration errors are printed as `Configuration error: ...`. Runtime errors
name the step that failed, for example `Management store: ...`,
`Token store: ...`, `cannot listen: ...`, `Startup error: ...`,
`Server error: ...` or `Stdio server error: ...`. All of them go to stderr.

## Output and logging

- stdout is reserved for MCP JSON-RPC in stdio mode. The only non-JSON output
  on stdout is the usage text for `help`.
- All diagnostics use a `log.Logger` writing to stderr, prefixed with the
  standard date/time.
- `serve` logs the data directory and the bound address. Databases are
  connected on first use, and the connection log masks the DSN.
- Errors that may echo a DSN are redacted where they are created, so neither
  the operator log nor MCP clients see it (see [Secret handling](#secret-handling)).

## Lifecycle

`main` loads `.env` from the working directory if one exists, then `run`
performs these steps in order:

1. Parse flags/environment (`config.ParseArgs`). Pure, no I/O.
2. Log configuration warnings and notices (legacy HTTP, `--listen` ignored in
   stdio).
3. Pick the data directory as described above, create it with `0700` and make
   it absolute (`config.PrepareDataDir`). An existing path that is not a
   directory is a configuration error (exit 2).
4. Dispatch to `runStdio` or `runServe`.

### stdio

- Serves one instance over `stdin`/`stdout` and opens no listener, regardless
  of `LISTEN` or `--listen`.
- Picks the instance in this order: `--instance`; the default environment
  database (`--dsn`/`DB_URL` or `DEFAULT_DB`); with a data directory and no
  environment database, the default saved in the store.
- An instance resolved through the store (a data directory is set, and either
  `--instance` is given or the environment defines no database) is connected
  on the first tool call. Otherwise the environment database is opened at
  startup, and an unreachable database is a startup failure (exit 1): a stdio
  client has no other route and must not receive a silent empty server.
- Returns 0 on EOF of stdin or when the context (SIGINT/SIGTERM) is cancelled;
  database pools are closed on the way out. The end of input also cancels the
  tool calls still running (mcp-go does so and offers no way to turn it off):
  each answers with an error, `context canceled`, instead of its result. A
  client that waits for its replies is not affected. A script that pipes in a
  fixed list of requests must keep stdin open until the replies have arrived.
- Answers both generations of the protocol, as the HTTP routes do: the
  `initialize` handshake of 2024-11-05 to 2025-11-25, or 2026-07-28 requests
  that carry their version in `_meta` and need no handshake.

### serve

1. Open the instance store and the token store in the data directory, register
   the environment databases and build the MCP router. A store that cannot be
   opened exits 1.
2. Bind the listener. An address conflict exits 1. No database has been opened
   yet: each one is connected on the first tool call that targets it, so an
   unreachable database never prevents startup.
3. Serve until the context is cancelled. Then stop accepting connections, log
   `Shutdown requested; draining connections (up to 10s)`, cancel every GET
   request still in flight, and wait up to 10 seconds for the rest. Cancelling
   ends the SSE and Streamable HTTP notification streams at once; a metadata
   GET caught by it fails instead of finishing. POST requests, which carry
   tool calls, keep running. Anything still running after 10 seconds is
   force-closed, and the process exits 0.

`/healthz` is a liveness probe, not a readiness probe: it stays 200 while the
process serves HTTP, including with zero or failing database instances. That
lets an orchestrator keep the container up while an operator repairs a DSN.

## Routes

| Path | Auth | Purpose |
|---|---|---|
| `/healthz` | none | Liveness, GET/HEAD |
| `/mcp` | MCP token | Unified gateway, Streamable HTTP |
| `/sse` + `/message` | MCP token | Unified gateway, legacy SSE |
| `/db/{id}/mcp` | MCP token | One instance, Streamable HTTP |
| `/db/{id}/sse` + `/db/{id}/message` | MCP token | One instance, legacy SSE |
| `/t/{token}/` + any route above | MCP token in the path | The same MCP routes, for clients that take only an address |
| `/api/...` | admin token | Management API used by the UI |
| `/` | none | Embedded management UI |

The unified gateway serves every instance the caller's token reaches. It
provides `list_instances`, and
its `query`, `execute`, `list_objects` and `describe_object` tools require an
`instance` argument. It has no default instance, so a call never lands on a
database the client did not name. A `/db/{id}/...` endpoint is bound to one
instance: its tools take no `instance` argument, reject one if supplied, and
their descriptions name the database and its dialect.

The SSE routes are for older clients: the MCP specification deprecated HTTP+SSE
in 2025-03-26, and its 2026-07-28 version lists only stdio and Streamable HTTP.

Instances come from the environment and from the instance store. Every tool
call looks its instance up again, so instances added, edited or deleted in the
UI take effect without a restart, including in sessions that are already open.

Streamable HTTP answers two generations of the protocol at the same address,
and the client chooses by its first request:

- 2026-07-28 has no handshake and no session. Every request carries the
  protocol version, the client and its capabilities in `params._meta`, and
  repeats its method in an `Mcp-Method` header, plus the tool in `Mcp-Name`
  for `tools/call`, next to `MCP-Protocol-Version`. `server/discover` lists
  the versions the server speaks. A request whose headers disagree with its
  body gets HTTP 400 and the JSON-RPC error `-32020` before any tool runs.
  No `Mcp-Session-Id` is issued.
- 2024-11-05 to 2025-11-25 follow mcp-go's session rules: `initialize` issues
  an `Mcp-Session-Id` header that clients must echo on later POSTs.

Tokens and the instances a token reaches are checked the same way in both.

SSE is always session-based: the `endpoint` event names the URL, with the
session id, to POST messages to. It carries the query string of the SSE
request, so a `?token=` credential reaches the message endpoint too.
A stream opened under `/t/<token>/` names its message endpoint under the same
prefix, encoded as the client sent it, so the token in the path reaches the
message endpoint as well.

Every MCP route, `/message` included and with or without the `/t/<token>/`
prefix, refuses a request body over 4 MiB with HTTP 413. That is mcp-go's
default, and earlier versions had no limit.

### Authentication

The MCP routes take the token in two ways:

- `/mcp`, `/sse`, `/message` and `/db/...` go through `tokens.Middleware`. It
  accepts `Authorization: Bearer <token>`, then the fallback `?token=<token>`
  for clients that cannot set headers.
- `/t/<token>/...` goes through `tokens.PathMiddleware`. The first segment
  after `/t/` is the token, percent-decoded, and only that token counts: a
  header or `?token=` is ignored. A path with an empty, `.` or `..` token
  (encoded or not), or with nothing after the token, gets 404. Otherwise the
  token is checked first, so a wrong token gets 401 whatever follows it. With
  a valid one, the router serves the rest of the path as if the prefix were
  not there, and anything but an MCP route gets 404: there is no
  `/t/<token>/api/...` and no UI under the prefix. These paths never reach
  the `ServeMux`, which would redirect a path holding `//`, `.` or `..` to its
  cleaned form before the token is checked. Under `/t/` such a path is not a
  route.

Both treat the token alike:

- Missing or invalid credentials get 401 with
  `WWW-Authenticate: Bearer realm="sql-mcp"`, plus `error="invalid_token"`
  when a credential was presented. When the token store fails, the middleware
  answers 503 rather than letting the request through.
- The middleware only authenticates the HTTP request. Every tool call checks
  the token again: revoking a token takes effect in sessions that are already
  open, including SSE sessions, and a token without execute permission cannot
  run `execute`. Creating the first token also locks out sessions that were
  opened anonymously; their next tool call is refused.
- While the store has no tokens and `AUTH_TOKEN` is unset, MCP routes accept
  anonymous requests, and any token in the path. Creating the first token
  turns authentication on for good; revoking every token does not turn it
  off.
- `AUTH_TOKEN` is accepted alongside the tokens created in the UI and may run
  `execute`.

`/healthz`, `/api/...` and the UI are outside these middlewares. MCP tokens do
not open the management API.

### Host header

The router passes `ALLOWED_HOSTS` to every MCP transport (unified and fixed
Streamable HTTP, SSE and its message endpoint), and mcp-go applies it as
protection against DNS rebinding. The check runs behind the token check, so a
missing or wrong token still gets 401 first. `/healthz`, `/api/...` and the
UI do not check the `Host`.

- Without `ALLOWED_HOSTS`: a request that arrives on a loopback address needs a
  loopback `Host` (`localhost`, an address of 127.0.0.0/8, `::1`) and gets
  `403 Forbidden: invalid Host header "..."` otherwise. A request that arrives
  on another address is not checked, so a container with a published port, or
  a server bound to a LAN address, needs no setting. A reverse proxy on the
  same machine that connects to `127.0.0.1` and forwards the public `Host`
  does need one: its requests arrive on the loopback address.
- With `ALLOWED_HOSTS` or `--allowed-hosts`: every request, on whatever
  address, needs a loopback `Host` or one of the listed hosts. Loopback names
  are always accepted; name every other host the clients use, IP addresses
  included.

The value is a comma-separated list of host names or IP addresses, each with
an optional port (IPv6 in brackets with a port: `[2001:db8::1]:8088`). An entry
without a port matches that host on any port; one with a port matches only
that port, and a `Host` without a port also matches an entry for port 80 or
443. Case is ignored and IP addresses compare by value. Blank entries are
skipped. An entry with a scheme, a path, credentials, a wildcard or a space is
a configuration error (exit 2) that names the setting and never the value.
Only `serve` reads the setting; `stdio` has no listener, so a shared `.env`
with a bad value cannot stop it. `serve` logs the list at startup.

### Admin token

`/api/...` goes through `adminauth.Guard.Middleware`, which takes the admin
token as `Authorization: Bearer <token>` only. It does not read `?token=`, so
the token stays out of addresses and access logs. A missing or wrong token gets
401 with `WWW-Authenticate: Bearer realm="sql-mcp-admin"` (plus
`error="invalid_token"` when a token was presented) and a JSON error body. This
covers every method and every path under `/api/`, including the 404 for an
unknown endpoint. The admin token does not open the MCP routes.

`serve` loads the token before it listens. After trimming, a token has at
least 16 characters, all visible ASCII (`!` to `~`, so no spaces), because the
UI must be able to send it in a header. It must also differ from `AUTH_TOKEN`,
or every MCP client holding that token could manage the server.

- `ADMIN_TOKEN` or `--admin-token`, when set, is the token, and the file is
  neither read nor created. A token that breaks the rules is a configuration
  error (exit 2). Prefer `ADMIN_TOKEN`: other users of the host can read
  `--admin-token` in the process list.
- Otherwise `<data-dir>/admin-token` holds it. On first start `serve` creates
  the file, failing if it already exists, with mode `0600` and a random
  `sqladmin_` token (256 bits). Later starts read it back. If the file grants
  access to group or other users, `serve` removes that access; it never
  widens the mode. Delete the file and restart to rotate the token. When two
  servers start on the same directory at once, the one that loses the race
  waits up to a second for the other's file and then uses the same token.
- A token file that is not a regular file, cannot be read or created, or
  holds a token that breaks the rules stops `serve` with
  `Startup error: admin token: ...` (exit 1). `serve` never falls back to an
  open management API.

The guard keeps only the SHA-256 digest of the token and compares digests in
constant time. The log says where the token came from and names the file, but
never prints the token.

The UI keeps the token in the browser's local storage and sends it in the
header. When storage refuses the write, the token lasts until the page is
closed. The prompt refuses a token with characters a browser cannot send in a
header and says so. The **Sign out** icon removes the token, clears everything loaded
with it and drops the replies to requests still in flight.

## Failure behaviour

| Situation | Result |
|---|---|
| No database configured | `serve` starts; `list_instances` returns an empty list |
| Unknown `{id}` under `/db/`, or one the token does not reach | 404, the same for both |
| Gateway call without `instance`, or naming an unknown one or one the token does not reach | tool error |
| Instance deleted while a session is open | that session's tool calls fail with a tool error |
| Invalid DSN or unreachable database | tool error `instance "x" is unavailable: ...` for calls that target it; other instances are unaffected |
| Token store unavailable | 503 on MCP routes |
| `Host` not accepted on an MCP route (see [Host header](#host-header)) | 403 `invalid Host header` |
| Request body over 4 MiB on an MCP route | 413 |
| `/t/` path without a token, or with nothing after it | 404 |
| Missing or wrong admin token | 401 on `/api/...` |
| Any of the above | `/healthz` → 200 |

A failed connection is not cached: the next call that targets the instance
tries again, and editing its DSN takes effect on that call.

The tool error keeps the driver's reason so the agent and the operator can act
on it, minus the credentials: the raw DSN, its password and credential query
values are removed. Hosts and ports in a driver message, such as
`dial tcp 10.0.0.5:5432: connect: connection refused`, are kept. Only clients
that passed authentication see these errors.

## Data directory

`serve` keeps three files in the data directory, all created with mode
`0600`:

- `instances.sqlite`: instances created in the UI and the saved default.
- `tokens.sqlite`: token digests (never the tokens themselves), the instances
  each token reaches, and whether authentication has been turned on.
- `admin-token`: the generated admin token, in plain text so that you can
  read it. `serve` does not create it while `ADMIN_TOKEN` or `--admin-token` is
  set, and ignores one generated earlier, which works again once the setting
  is removed; delete it to retire that token.

Back up the directory as a whole. Deleting `tokens.sqlite` drops every token
and returns MCP routes to anonymous access unless `AUTH_TOKEN` is set.
Deleting `admin-token` makes the next start generate a new admin token.

## Secret handling

- `dsn.Mask` masks the userinfo password and the values of credential query
  parameters (`password`, `passwd`, `pass`, `pwd`, `sslpassword`, `secret`,
  `client_secret`, `token`, `access_token`, `auth_token`, `api_key`,
  `apikey`). It is used for connection logs.
- `dsn.RedactError` replaces the raw DSN, its password (decoded and
  percent-encoded) and those query values with `***` in an error message,
  while keeping `errors.Is` and `errors.As` working. Connection and DSN
  parsing errors are wrapped with it where they are created.
- Duplicate `DB_{ID}_URL` ids are reported by variable name, never by value.
- Tokens are shown once, at creation, and stored as SHA-256 digests.
- `serve` does not log the path or query of an MCP request, so a token in
  `/t/<token>/` or `?token=` stays out of its log. The management API logs the
  path of a request that fails unexpectedly; its paths hold no token.
- The admin token is never logged; the log names its source or its file. In
  memory the server keeps only its SHA-256 digest.
- Credentials come from flags, the environment, or `.env` for local
  development; nothing is hardcoded. Tests generate their tokens at run time.

## Known limitations

- Connection timeouts are the driver defaults: the first call to a database
  on an unroutable host can wait for the driver's timeout.
- The admin token is one shared credential: there are no user accounts,
  roles or audit trail, and anyone who has it can manage instances and tokens
  and browse table metadata.
- The UI keeps the admin token in local storage, where any script running on
  the same origin can read it.
- Neither the admin token nor MCP tokens are encrypted in transit; `serve`
  speaks plain HTTP. Use a TLS reverse proxy or a VPN for remote access.
- A token's instances are set when it is created. To change them, create a
  new token and revoke the old one.
- The path form and `?token=` put the credential in the address. Reverse
  proxies, APM agents and access logs in front of `serve` can record it, and
  it lands in client configuration files and shell history. Redact `/t/*` and
  `token=` in those logs, and prefer the `Authorization` header where the
  client supports one. If an address leaks, revoke its token.

## Assembly

`runManagedServe` (`cmd/sql-mcp/management.go`) opens the stores, loads the
admin token with `adminauth.Load`, opens the listener and handles shutdown.
`openStores` opens both stores and links them: the token store checks the
instances of a new token against the instance manager's list, environment
instances included, and the instance manager calls `auth.ForgetInstance`
inside the transaction that creates or deletes an instance, so the change
commits only once the token store has dropped the grants held under its ID.
`auth.ForgetInstance` also counts the drops per ID: a token being created for an
instance that was deleted or created again meanwhile fails with
`tokens.ErrConflict` (409) and stores nothing, and the token store lists the
instances without holding its own lock, so the two stores never wait for each
other. The routes are assembled by two helpers that the tests use as well:

- `newManagedRouter(manager, auth)` builds the `routing.Router` over the
  instance manager. Its authorizer runs `auth.Authorize` on every tool call
  with the target instance and the token that either middleware put in the
  request context, before the instance is looked up; only `list_instances`
  may name no instance. Its scope,
  `auth.Scope`, is read once per `list_instances` call to filter the list,
  and once per request to a fixed route, which answers 404 for an instance
  the token does not reach, exactly as for a missing one, and 503 when the
  token store fails. `routing.WithBasePath` hands it `tokens.PathPrefix`, so
  SSE streams opened under `/t/<token>/` announce their message endpoint
  there.
- `newManagedHandler(manager, auth, router, guard)` builds the `ServeMux`. It
  also returns the function that shutdown calls to cancel the GET requests in
  flight, which ends the long-lived streams. It mounts:
  - `/healthz`;
  - `/api/` behind `guard.Middleware`, the admin token check. Behind it, a
    second `ServeMux` holds:
    - `/api/tokens` on the token store;
    - `/api/instances`, `/api/settings` and `/api/connection/test` on the
      instance manager, except `/api/instances/{id}/objects`, which the
      router serves through calls that cannot run SQL;
    - a JSON 404 for any other `/api/` path;
  - `/mcp`, `/sse`, `/message` and `/db/` behind `tokens.Middleware`;
  - `/t/` behind `tokens.PathMiddleware`, which hands the request to the
    router alone, not back to the mux, so the prefix opens no API route and
    no UI file. A request whose escaped path starts with `/t/` goes to the
    middleware before the mux sees it, so the mux never cleans or redirects
    it; the mux's own `/t/` pattern only receives the escaped spelling
    `/%74/...`, which the middleware refuses;
  - the UI at `/`. `ServeMux` prefers longer patterns, so the UI never shadows
    an API or MCP route.

### Container

The `Dockerfile` runs `serve --data-dir /app/data` with `LISTEN=:8088`, because
inside a container the server has to bind every interface; the process default
stays loopback. `docker-compose.yml` mounts `./data` on `/app/data`, so the
stores and the default SQLite database survive restarts, and publishes port
8088 on every host interface. The admin token protects the management API;
the container generates it in `/app/data/admin-token`, which is
`./data/admin-token` on the host, unless `ADMIN_TOKEN` is set. On Linux the
file belongs to root, so read it with
`docker compose exec sql-mcp cat /app/data/admin-token`. Without TLS, publish
the port only on a trusted network.

## Tests

- `internal/config/command_test.go`: command parsing, precedence, legacy
  detection, notices, data-dir preparation and usage text.
- `internal/config/config_test.go`: the admin token setting in `serve`, with
  refused tokens (too short, spaces, other characters, equal to `AUTH_TOKEN`)
  and `stdio` ignoring it.
- `internal/adminauth/adminauth_test.go`: where the admin token comes from,
  the generated file (format, mode `0600`, reuse, an edited token, group and
  other access removed but a mode never widened, an existing file never
  replaced), two servers creating the file at once, refused tokens and files,
  and the middleware's answers to missing, wrong and right tokens.
- `internal/adminauth/adminauth_unix_test.go`: a FIFO at the token path is
  refused without blocking.
- `internal/dsn/mask_test.go`: masking and redaction.
- `internal/config/mask_test.go`: the duplicate-id error names variables, not
  values.
- `internal/server/app_test.go`: startup and connection errors stay free of
  DSN secrets, including a driver error that repeats the DSN.
- `cmd/sql-mcp/management_test.go`: the assembled handler: `/healthz` without
  databases, token enforcement on every MCP route, Streamable HTTP against
  SQLite fixtures, the exact SSE `endpoint` events, MCP under `/t/<token>/`
  (both transports, a reader token refused `execute`, revocation, 404 for
  `/healthz`, the UI and the API under the prefix, and no redirect for `//`,
  `.` or `..` there), and the management API
  (instance and token lists, metadata through the router, the JSON 404 for
  unknown paths). It also checks that environment instances are read-only,
  that the metadata API rejects bad parameters, that every `/api/` route and
  method refuses a missing or wrong admin token without changing state, and
  that neither kind of token opens the other's routes.
- `cmd/sql-mcp/serve_test.go`: shutdown ends open SSE streams, including ones
  under `/t/<token>/`, instead of force-closing them at the deadline.
- `cmd/sql-mcp/main_test.go`: exit codes, stdout purity in stdio, `LISTEN`
  being ignored by stdio, cancellation, a store error in stdio reaching the
  log, serve startup and shutdown with `--data-dir`, `--dsn` databases and
  `--auth-token` wired into serve, listen conflicts and the legacy notice. For
  the admin token: generating and reusing the file without logging the token,
  `ADMIN_TOKEN` taking precedence, and refusing to start with a short token,
  an unusable file or a file holding `AUTH_TOKEN`.
- `internal/routing/routing_test.go`: gateway and fixed-endpoint routing,
  per-call authorization, SSE message endpoints announced under the base
  path, unknown and failed instances, and DSN secrets kept out of tool errors.
- `internal/tokens/*_test.go`: the token store, bootstrap, the header and query
  middleware, and the path middleware (escaped tokens, malformed paths, wrong
  tokens with a valid one in the header or query, revocation and a closed
  store).

Fixtures are created per test in temporary directories; tokens are random per
run. No fixture values are asserted as production constants.
