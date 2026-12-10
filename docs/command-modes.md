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
| 2 | Invalid command line or environment (unknown command, bad flag, missing DSN where one is required, `DEFAULT_DB` naming no database, data directory is a file) |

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
  database pools are closed on the way out.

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
| `/api/...` | none | Management API used by the UI |
| `/` | none | Embedded management UI |

The unified gateway serves every instance. It provides `list_instances`, and
its `query`, `execute`, `list_objects` and `describe_object` tools require an
`instance` argument. It has no default instance, so a call never lands on a
database the client did not name. A `/db/{id}/...` endpoint is bound to one
instance: its tools take no `instance` argument, reject one if supplied, and
their descriptions name the database and its dialect.

Instances come from the environment and from the instance store. Every tool
call looks its instance up again, so instances added, edited or deleted in the
UI take effect without a restart, including in sessions that are already open.

Streamable HTTP follows mcp-go's session rules: `initialize` issues an
`Mcp-Session-Id` header that clients must echo on later POSTs. Over SSE, the
`endpoint` event names the URL to POST messages to. It carries the query string
of the SSE request, so a `?token=` credential reaches the message endpoint too.

### Authentication

MCP routes go through `tokens.Middleware`:

- It accepts `Authorization: Bearer <token>`, then the fallback
  `?token=<token>` for clients that cannot set headers.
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
  anonymous requests. Creating the first token turns authentication on for
  good; revoking every token does not turn it off.
- `AUTH_TOKEN` is accepted alongside the tokens created in the UI and may run
  `execute`.

`/healthz`, `/api/...` and the UI are outside the middleware. MCP tokens do
not protect the management API, so bind `serve` to loopback (the default) or a
trusted network.

## Failure behaviour

| Situation | Result |
|---|---|
| No database configured | `serve` starts; `list_instances` returns an empty list |
| Unknown `{id}` under `/db/` | 404 |
| Gateway call without `instance`, or naming an unknown one | tool error |
| Instance deleted while a session is open | that session's tool calls fail with a tool error |
| Invalid DSN or unreachable database | tool error `instance "x" is unavailable: ...` for calls that target it; other instances are unaffected |
| Token store unavailable | 503 on MCP routes |
| Any of the above | `/healthz` → 200 |

A failed connection is not cached: the next call that targets the instance
tries again, and editing its DSN takes effect on that call.

The tool error keeps the driver's reason so the agent and the operator can act
on it, minus the credentials: the raw DSN, its password and credential query
values are removed. Hosts and ports in a driver message, such as
`dial tcp 10.0.0.5:5432: connect: connection refused`, are kept. Only clients
that passed authentication see these errors.

## Data directory

`serve` keeps two SQLite stores in the data directory, both created with mode
`0600`:

- `instances.sqlite`: instances created in the UI and the saved default.
- `tokens.sqlite`: token digests (never the tokens themselves) and whether
  authentication has been turned on.

Back up the directory as a whole. Deleting `tokens.sqlite` drops every token
and returns MCP routes to anonymous access unless `AUTH_TOKEN` is set.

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
- Credentials come from flags, the environment, or `.env` for local
  development; nothing is hardcoded. Tests generate their tokens at run time.

## Known limitations

- Connection timeouts are the driver defaults: the first call to a database
  on an unroutable host can wait for the driver's timeout.
- The management API and UI have no login. Anyone who can reach the port can
  manage instances and tokens and browse table metadata.
- A token can reach every instance.
- `?token=` puts the credential in the URL, where proxies and access logs can
  record it. Prefer the `Authorization` header.

## Assembly

`runManagedServe` (`cmd/sql-mcp/management.go`) opens the stores and the
listener and handles shutdown. The routes are assembled by two helpers that
the tests use as well:

- `newManagedRouter(manager, auth)` builds the `routing.Router` over the
  instance manager. Its authorizer runs `auth.Authorize` on every tool call
  with the token that the middleware put in the request context.
- `newManagedHandler(manager, auth, router)` builds the `ServeMux`. It also
  returns the function that shutdown calls to cancel the GET requests in
  flight, which ends the long-lived streams. It mounts:
  - `/healthz`;
  - `/api/tokens` on the token store;
  - `/api/instances`, `/api/settings` and `/api/connection/test` on the
    instance manager, except `/api/instances/{id}/objects`, which the router
    serves through calls that cannot run SQL;
  - a JSON 404 for any other `/api/` path;
  - `/mcp`, `/sse`, `/message` and `/db/` behind `tokens.Middleware`;
  - the UI at `/`. `ServeMux` prefers longer patterns, so the UI never shadows
    an API or MCP route.

### Container

The `Dockerfile` runs `serve --data-dir /app/data` with `LISTEN=:8088`, because
inside a container the server has to bind every interface; the process default
stays loopback. `docker-compose.yml` mounts `./data` on `/app/data`, so the
stores and the default SQLite database survive restarts, and publishes port
8088 on every host interface. Since the management API has no login, publish
that port only on a trusted network.

## Tests

- `internal/config/command_test.go`: command parsing, precedence, legacy
  detection, notices, data-dir preparation and usage text.
- `internal/dsn/mask_test.go`: masking and redaction.
- `internal/config/mask_test.go`: the duplicate-id error names variables, not
  values.
- `internal/server/app_test.go`: startup and connection errors stay free of
  DSN secrets, including a driver error that repeats the DSN.
- `cmd/sql-mcp/management_test.go`: the assembled handler: `/healthz` without
  databases, token enforcement on every MCP route, Streamable HTTP against
  SQLite fixtures, the exact SSE `endpoint` events, and the management API
  (instance and token lists, metadata through the router, the JSON 404 for
  unknown paths). It also checks that environment instances are read-only and
  that the metadata API rejects bad parameters.
- `cmd/sql-mcp/serve_test.go`: shutdown ends open SSE streams instead of
  force-closing them at the deadline.
- `cmd/sql-mcp/main_test.go`: exit codes, stdout purity in stdio, `LISTEN`
  being ignored by stdio, cancellation, a store error in stdio reaching the
  log, serve startup and shutdown with `--data-dir`, `--dsn` databases and
  `--auth-token` wired into serve, listen conflicts and the legacy notice.
- `internal/routing/routing_test.go`: gateway and fixed-endpoint routing,
  per-call authorization, unknown and failed instances, and DSN secrets kept
  out of tool errors.
- `internal/tokens/*_test.go`: the token store, bootstrap and the middleware.

Fixtures are created per test in temporary directories; tokens are random per
run. No fixture values are asserted as production constants.
