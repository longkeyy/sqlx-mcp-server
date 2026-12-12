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
sql-mcp admin reset-password [flags]
                          forget the admin password, or set a new one from stdin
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
| `--data-dir` | `DATA_DIR` | Directory for the instance and token stores and the admin password hash |
| `--auth-token` | `AUTH_TOKEN` | Legacy MCP token with execute permission |
| `--admin-token` | `ADMIN_TOKEN` | Static management credential for `serve`: at least 16 visible ASCII characters, other than `AUTH_TOKEN`; empty means the admin password chosen in the UI |
| `--allowed-hosts` | `ALLOWED_HOSTS` | `Host` header values the MCP routes of `serve`, and the setting of the first admin password, accept besides loopback names; see [Host header](#host-header) |
| `--password-stdin` | none | With `admin reset-password`: set the password to the first line of standard input instead of forgetting it |

Command-line flags win over environment variables. Named databases come from
`DB_{ID}_URL`, `DB_{ID}_NAME` and `DB_{ID}_MEMO`; `DEFAULT_DB` selects the
default id. The management UI lists these environment databases as read-only
"external" instances; instances created in the UI are stored in the data
directory.

When neither `--data-dir` nor `DATA_DIR` is set, every command uses `./data`
if `./data/instances.sqlite` exists, so stdio finds the instances that `serve`
saved. Otherwise `serve` and `admin` fall back to `./data` and stdio runs
without a store.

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
| 1 | Runtime failure: a store cannot be opened, the listen address is unavailable, the stdio instance is unknown or its database unreachable, `admin reset-password` cannot remove or write the password file |
| 2 | Invalid command line or environment (unknown command, bad flag, missing DSN where one is required, `DEFAULT_DB` naming no database, data directory is a file, an invalid `ALLOWED_HOSTS` entry); for `admin reset-password --password-stdin`, a password that is missing, too long to be one, or against the rules |

Configuration errors are printed as `Configuration error: ...`. Runtime errors
name the step that failed, for example `Management store: ...`,
`Token store: ...`, `cannot listen: ...`, `Startup error: ...`,
`Server error: ...` or `Stdio server error: ...`. All of them go to stderr. The
`admin` command prints plain `Error: ...` lines instead, for the person who ran
it.

## Output and logging

- stdout is reserved for MCP JSON-RPC in stdio mode. The only non-JSON output
  on stdout is the usage text for `help` and the result of `admin
  reset-password`.
- All diagnostics use a `log.Logger` writing to stderr, prefixed with the
  standard date/time.
- `serve` logs the data directory and the bound address. Databases are
  connected on first use, and the connection log masks the DSN.
- Errors that may echo a DSN are redacted where they are created, so neither
  the operator log nor MCP clients see it (see [Secret handling](#secret-handling)).

## Lifecycle

`main` loads `.env` from the working directory if one exists, then `run`
performs these steps in order:

1. Parse flags/environment (`config.ParseArgs`). Pure, no I/O. For `admin` it
   returns here with the flags and `AUTH_TOKEN` and `DATA_DIR` alone: nothing
   else is read, so a bad `DB_{ID}_URL` or a short `ADMIN_TOKEN` cannot stand
   in the way of the command.
2. Run `admin reset-password` and exit with its result (see
   [Admin commands](#admin-commands)). It comes before the data directory is
   prepared, so it creates none.
3. Log configuration warnings and notices (legacy HTTP, `--listen` ignored in
   stdio).
4. Pick the data directory as described above, create it with `0700` and make
   it absolute (`config.PrepareDataDir`). An existing path that is not a
   directory is a configuration error (exit 2).
5. Dispatch to `runStdio` or `runServe`.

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
| `/api/admin/status`, `/api/admin/setup`, `/api/admin/login` | none | Admin sign-in: which form to show, choosing the first password, signing in |
| `/api/...` | admin session or `ADMIN_TOKEN` | Management API used by the UI, including `/api/admin/logout` and `/api/admin/password` |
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
UI do not check the `Host`, except `POST /api/admin/setup`, which applies a
simpler rule of its own (see [Admin password](#admin-password)).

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

### Admin password

`/api/...` goes through `adminauth.Guard.Middleware`, which takes one of two
credentials, as `Authorization: Bearer <token>` only: a **session token**, which
signing in with the admin password hands out, or `ADMIN_TOKEN`, when one is
configured. It does not read `?token=`, so the credential stays out of
addresses and access logs, and the API sets no cookie. A missing or wrong
credential gets 401 with `WWW-Authenticate: Bearer realm="sql-mcp-admin"` (plus
`error="invalid_token"` when one was presented) and a JSON error body. This
covers every method and every path under `/api/`, including the 404 for an
unknown endpoint, except the three public routes below. The admin credentials do
not open the MCP routes.

**The password.** `<data-dir>/admin-password.hash` holds one line, the PHC
string of an argon2id hash, `$argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>`, with a
16-byte salt and a 32-byte key, mode `0600`. A password is 10 to 256 characters,
counted as Unicode code points, valid UTF-8, not trimmed and not normalized,
and not `AUTH_TOKEN`: or every MCP client holding that token could sign in to
the management UI. `serve` refuses to start (`Startup error: ...`, exit 1) when
the stored password is `AUTH_TOKEN`, as it can be if that setting was changed to
the password later; `admin reset-password` is the way out.

The file is read when a request needs it and never cached, so a change from
outside reaches a running server at once. Whatever is at the path and cannot be
used counts as a password that is set but cannot be checked: a damaged hash,
parameters beyond the limits (`t` up to 10, `p` up to 16, `m` from 8 times `p`
KiB to 256 MiB, a key of 16 to 64 bytes), a directory or another file that is not
regular, a file over 4 KiB, one that cannot be read. Signing in then answers 500
with the reason in the log, and setup stays closed: a broken file must not hand
the server to whoever arrives first. The 500 is the answer to `ADMIN_TOKEN`
typed as the password too, because a session is tied to the file and there is
none it can be tied to; the UI cannot be signed in to until the path is
cleared. `ADMIN_TOKEN` as a Bearer header goes on opening the API, and
`admin reset-password` clears the path.

**Routes.** `status`, `setup` and `login` are mounted at their exact paths on
the outer mux, in front of the guard. `logout` and `password` sit behind it, and
so does every other path under `/api/admin/`: 401 without a credential, 404
with one.

| Request | Answers |
|---|---|
| `GET /api/admin/status` | 200 `{"state": "setup" or "ready", "password": bool}`. `setup` means no `ADMIN_TOKEN` and no password file; `password` is whether a file is there, usable or not. |
| `POST /api/admin/setup` `{"password"}` | 201 `{"token", "expires_at"}`. 409 when `ADMIN_TOKEN` or a password exists; 400 for a password against the rules; 403 for a `Host` that is not allowed; 503 when the server is busy. |
| `POST /api/admin/login` `{"password"}` | 200 `{"token", "expires_at"}`. 401 for a wrong password; 409 when none is set yet; 429 while the client waits; 500 when the file is unusable; 503 when busy. `ADMIN_TOKEN` is accepted as the password. |
| `POST /api/admin/logout` | 204, and the session that sent it ends. `ADMIN_TOKEN` is no session: the answer is the same and nothing happens. |
| `POST /api/admin/password` `{"current", "new"}` | 200 with a new session, and every other session ends. 403 for a wrong current password (never 401, which clients read as "the session ended"); 400; 409 when none is set, or when the file changed during the request; 429; 500; 503. |

Every answer carries `Cache-Control: no-store` and `X-Content-Type-Options:
nosniff`, none carries `Access-Control-*`, and a wrong method gets 405 with
`Allow`. The three POST routes take `Content-Type: application/json` only (a
charset of UTF-8 is fine; anything else, none included, gets 415), a body of at
most 8 KiB (413), and exactly one JSON object with the fields above (400
`invalid JSON body`; the message never says where it went wrong). Errors are
`{"error": "..."}`. A page on another site can send none of this without a
preflight, and the preflight gets no answer.

**Setup.** Whoever asks first sets the password, from any address. The file is
created with `O_EXCL`, so when many first visitors arrive together exactly one
gets 201 and the rest 409. A request is refused with 403 only when its `Host` is
not a loopback name (`localhost`), an IP address, or a name in `ALLOWED_HOSTS`,
the setting the MCP routes read as well (see [Host header](#host-header)): a web
page on another site can point its own domain at the server and send a
visitor's browser to it, but the `Host` it sends names that domain. The refusal
is logged with the `Host` and the remote address, and the answer names
`ALLOWED_HOSTS`. Signing in checks no `Host`.

**Sign-in.** `login` goes in this order, which is the whole defence: refuse what
costs nothing to refuse (method, content type, size, JSON, an empty password, no
password set yet); then a client that is locked (429); then `ADMIN_TOKEN`, which
needs no hash; and only then the hash. Hashes are computed one at a time: one
derivation runs and up to four wait, and any request beyond that gets 503 with
`Retry-After: 1` and does not count as a guess. A derivation takes 64 MiB, up to
twice that while the garbage collector catches up.

**Throttle.** A wrong password at `login`, and a wrong current password at
`password`, counts against the client: the host part of `RemoteAddr`, an IPv6
address by its /64, never `X-Forwarded-For`. The first 5 failures wait for
nothing; each further one locks the client for 1 second, doubling up to 5
minutes. A request that arrives during a lock gets 429 (`{"error",
"retry_after"}` and `Retry-After`, in whole seconds, rounded up) before anything
is checked, and counts for nothing: it adds no failure and does not lengthen the
lock. A success clears the count. The table holds 1024 clients at most, the one
that failed longest ago leaving first, and lives in memory, so a restart clears
it.
Clients behind one address (NAT, Docker Desktop, a proxy on the same machine)
share an allowance.

**Sessions.** A session token is `sqlsess_` and 64 hex characters (256 random
bits), valid for 24 hours from the sign-in. The server keeps only its SHA-256
digest, in memory, at most 100 of them (a new one ends the oldest), so a restart
ends every session. A session also remembers the SHA-256 of the password file as
it was when the password was checked, and is valid only while the file holds
exactly that. Changing the password, or any change to the file by another
process, `admin reset-password` included, ends every session at its next
request, those that `ADMIN_TOKEN` signed in as well.

**Log.** At startup: whether `ADMIN_TOKEN` is set and whether a password is; a
warning when no password is set and the listener is not a loopback address,
because the first visitor would choose it; a note when an `admin-token` file of
an earlier version is left in the data directory (a warning while setup is open),
and a warning for an unusable password file that names `admin reset-password`.
While running: the password being set or changed, setups refused for their
`Host`, and clients being locked, each with the remote address. No password,
token or hash is logged.

The UI trades the password for a session, keeps the session token in the
browser's local storage and sends it in the header. When storage refuses the
write, the token lasts until the page is closed. Its dialog asks for a new
password when the status is `setup` and for the password when it is `ready`,
shows the wait after a 429, and refuses nothing a password may hold: the
password travels in the JSON body, never through the checks that keep a token
fit for a header. The **Sign out** icon ends the session on the server, removes
the token, clears everything loaded with it and drops the replies to requests
still in flight.

### Admin commands

`sql-mcp admin reset-password [--data-dir DIR] [--password-stdin]` changes the
password file in the data directory and nothing else. It opens no database,
reads no setting of `serve` (a bad `DB_{ID}_URL` or a short `ADMIN_TOKEN` does
not matter), creates no directory and starts no server. The data directory is
found as for `serve`: `--data-dir`, then `DATA_DIR`, then `./data`.

- Without `--password-stdin` it removes whatever is at the path of the file: the
  password, or a damaged file, a link or an empty directory that the server
  would treat as a password it cannot use. A directory with files in it is left
  alone and reported. Unless `ADMIN_TOKEN` is set, the next visitor to the UI
  chooses a new password; the message says so, and says how to choose it
  yourself first.
- With `--password-stdin` it stores the hash of the first line of standard
  input, as setup does, replacing what is there atomically (a temporary file in
  the same directory, renamed): the password, or anything else the other form
  removes, an empty directory included, and again not a directory with files in
  it. The password is the line as typed: only the line break, and a carriage
  return before it, is taken off. The rules are those of the UI, and
  `AUTH_TOKEN` is read from its flag or the environment. The data directory has
  to exist, or a mistyped one would be given a password that no server reads.
  No window opens in which the first visitor could choose the password; an empty
  directory is removed an instant before the rename, and a visitor who chose a
  password in that instant would have it replaced, and their session ended, by
  yours.
- Run it as the user the server runs as. The file it makes belongs to whoever
  made it and is private to that user (mode `0600`), so a file made by `root`
  with `sudo` cannot be read by a server that runs as someone else: sign-ins
  then answer 500, setup stays closed, and the log names this command. In a
  container, `docker compose exec` runs it as the container's user, which is the
  server's.
- It prints the absolute path of the file it looked at, and whether anything was
  there, so that a mistyped `--data-dir` does not pass for a success. Results go
  to stdout and errors to stderr as `Error: ...`; the exit codes are in the
  table above.

A running server notices at once: it reads the file for every request, and a
session is valid only while the file holds what it held at sign-in, so every
session ends at its next request.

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
| Missing or invalid admin credential | 401 on `/api/...` |
| Wrong password at `/api/admin/login` | 401; 429 with `Retry-After` once the client has failed five times |
| More passwords being checked than the server queues | 503 with `Retry-After: 1` |
| Damaged password file, or anything else at its path | 500 at `login`, a typed `ADMIN_TOKEN` included, and at `password`; setup stays closed; `ADMIN_TOKEN` as a Bearer header still works |
| `Host` not accepted at `/api/admin/setup` (see [Admin password](#admin-password)) | 403 |
| Any of the above | `/healthz` → 200 |

A failed connection is not cached: the next call that targets the instance
tries again, and editing its DSN takes effect on that call.

The tool error keeps the driver's reason so the agent and the operator can act
on it, minus the credentials: the raw DSN, its password and credential query
values are removed. Hosts and ports in a driver message, such as
`dial tcp 10.0.0.5:5432: connect: connection refused`, are kept. Only clients
that passed authentication see these errors.

## Data directory

`serve` keeps these files in the data directory, all created with mode `0600`:

- `instances.sqlite`: instances created in the UI and the saved default.
- `tokens.sqlite`: token digests (never the tokens themselves), the instances
  each token reaches, and whether authentication has been turned on.
- `admin-password.hash`: the argon2id hash of the admin password. It appears
  when the first password is chosen, or by `admin reset-password
  --password-stdin`, not at start. The password is not in it, but the file
  allows guessing offline, so keep the directory private. A file `admin-token`
  left by an earlier version is not read; `serve` names it in its log, and you
  can delete it.

Back up the directory as a whole. Deleting `tokens.sqlite` drops every token
and returns MCP routes to anonymous access unless `AUTH_TOKEN` is set.
Deleting `admin-password.hash` forgets the password, and unless `ADMIN_TOKEN` is
set the next visitor to the UI chooses a new one; `admin reset-password` does
the same and says what it did.

## Secret handling

- `dsn.Mask` masks the userinfo password and the values of credential query
  parameters (`password`, `passwd`, `pass`, `pwd`, `change password`,
  `sslpassword`, `secret`, `client_secret`, `token`, `access_token`,
  `auth_token`, `api_key`, `apikey`). Logs, error redaction and the Edit
  view match decoded names without regard to case or surrounding whitespace.
- `dsn.RedactError` replaces the raw DSN, its password (decoded and
  percent-encoded) and those query values with `***` in an error message,
  while keeping `errors.Is` and `errors.As` working. Connection and DSN
  parsing errors are wrapped with it where they are created.
- `dsn.Redact` removes the password and nonempty credential parameters before
  the UI loads a saved connection. `dsn.KeepSecrets` restores omitted values
  on save or test. It can reuse a password even at a different host; see
  [Editing a saved connection](management-ui.md#editing-a-saved-connection)
  for the merge rules and driver boundaries.
- Duplicate `DB_{ID}_URL` ids are reported by variable name, never by value.
- Tokens are shown once, at creation, and stored as SHA-256 digests.
- `serve` does not log the path or query of an MCP request, so a token in
  `/t/<token>/` or `?token=` stays out of its log. The management API logs the
  path of a request that fails unexpectedly; its paths hold no token.
- The admin password, its session tokens and `ADMIN_TOKEN` are never logged;
  the log says whether they are set. On disk the password is an argon2id hash.
  In memory the server keeps SHA-256 digests of the session tokens and of
  `ADMIN_TOKEN`, and a password only for as long as the request that carries it.
- Credentials come from flags, the environment, or `.env` for local
  development; nothing is hardcoded. Tests generate their tokens at run time.

## Known limitations

- Connection timeouts are the driver defaults: the first call to a database
  on an unroutable host can wait for the driver's timeout.
- The admin password is one shared credential: there are no user accounts,
  roles or audit trail, and anyone who signs in, or holds `ADMIN_TOKEN`, can
  manage instances and tokens and browse table metadata.
- Until a password exists, or `ADMIN_TOKEN` is set, whoever opens the UI first
  chooses the password, from any address. Where others can reach the port, set
  `ADMIN_TOKEN` or open the UI first; `serve` warns at startup.
- The UI keeps its session token in local storage, where any script running on
  the same origin can read it. It ends after 24 hours, on sign-out, on a
  change of the password and on a restart.
- Neither the admin password, its sessions, `ADMIN_TOKEN` nor MCP tokens are
  encrypted in transit; `serve` speaks plain HTTP. Use a TLS reverse proxy or a
  VPN for remote access.
- The throttle counts per client address, in memory: clients behind one NAT or
  proxy share it, and a restart clears it.
- A token's instances are set when it is created. To change them, create a
  new token and revoke the old one.
- The path form and `?token=` put the credential in the address. Reverse
  proxies, APM agents and access logs in front of `serve` can record it, and
  it lands in client configuration files and shell history. Redact `/t/*` and
  `token=` in those logs, and prefer the `Authorization` header where the
  client supports one. If an address leaks, revoke its token.

## Assembly

`runManagedServe` (`cmd/sql-mcp/management.go`) opens the stores, loads the
admin guard with `adminauth.Load` (it takes `ADMIN_TOKEN`, the data directory,
`ALLOWED_HOSTS` and `AUTH_TOKEN`), logs how the UI is signed in to, opens the
listener and handles shutdown.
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
  - `/api/admin/status`, `/api/admin/setup` and `/api/admin/login`, in front of
    the guard (`guard.Register` mounts them, and the two below);
  - `/api/` behind `guard.Middleware`, the admin credential check. Behind it, a
    second `ServeMux` holds:
    - `/api/admin/logout` and `/api/admin/password`;
    - `/api/tokens` on the token store;
    - `/api/instances`, `/api/settings` and `/api/connection/test` on the
      instance manager. [Editing a saved connection](management-ui.md#editing-a-saved-connection)
      uses `GET /api/instances/{id}/connection`, `PATCH /api/instances/{id}`
      with `keep_secrets` and `POST /api/instances/{id}/connection/test`.
      The router handles `/api/instances/{id}/objects` separately through
      calls that cannot run SQL;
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
8088 on every host interface. The admin password protects the management API:
the first visit chooses it, unless `ADMIN_TOKEN` is set, so put `ADMIN_TOKEN` in
`.env` before the first start where others can reach the port. The hash is in
`/app/data/admin-password.hash`, which is `./data/admin-password.hash` on the
host, owned by root on Linux. To forget the password, run
`docker compose exec sql-mcp /app/sql-mcp admin reset-password --data-dir
/app/data`; to choose the new one from a pipe, add `-T` to `exec` and
`--password-stdin` to the command. Without TLS, publish the port only on a
trusted network.

## Tests

- `internal/config/command_test.go`: command parsing, precedence, legacy
  detection, notices, data-dir preparation and usage text.
- `internal/config/config_test.go`: the admin token setting in `serve`, with
  refused tokens (too short, spaces, other characters, equal to `AUTH_TOKEN`)
  and `stdio` ignoring it.
- `internal/adminauth/adminauth_test.go`: the rules for `ADMIN_TOKEN`.
- `internal/adminauth/password_test.go`: the PHC string, salts, verification
  with the parameters of the stored hash and the limits on them, the password
  rules (length in characters, `AUTH_TOKEN`) and the slot that lets one
  derivation run and a few wait.
- `internal/adminauth/passwordfile_test.go` and `passwordfile_unix_test.go`: an
  absent, empty and unusable file (a FIFO is refused without blocking), the
  exclusive create with one winner among many callers, the replace that refuses
  a file that changed, mode `0600`.
- `internal/adminauth/throttle_test.go`, `session_test.go`, `host_test.go`: the
  lock schedule on an injected clock, client keys and the bound on them;
  sessions (issue, expiry, eviction, digests only, the file epoch); and the
  `Host` rule, compared with what mcp-go does with the same headers.
- `internal/adminauth/handler_test.go` and `guard_test.go`: the five routes
  through `httptest` (content types, sizes, methods, headers, 409 races, 429 and
  503, the order of the checks in `login`, an unusable file, `ADMIN_TOKEN`
  beside a damaged one) and the guard (loading, the middleware, sessions that
  end when the file changes, refusing a stored password that is `AUTH_TOKEN`).
- `internal/adminauth/reset_test.go` and `reset_unix_test.go`: removing and
  writing the password from outside, with what is in the way (links, a FIFO,
  directories) and a directory that cannot be written.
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
  method refuses a missing or wrong admin credential without changing state,
  and that neither kind of token opens the other's routes.
- `cmd/sql-mcp/management_admin_test.go`, `management_origin_test.go`,
  `management_log_test.go`: only the three sign-in routes answer without
  credentials, setup answers only to the hosts it allows, one of many first
  visitors sets the password, the password is kept only as a hash, the sign-in
  routes grant other sites nothing, and what the startup log says about the
  password.
- `cmd/sql-mcp/admin_test.go`: `admin reset-password` against a running
  server, from standard input, before the first start, with a password as
  typed, with what it refuses, and with the data directory found as `serve`
  finds it.
- `cmd/sql-mcp/serve_test.go`: shutdown ends open SSE streams, including ones
  under `/t/<token>/`, instead of force-closing them at the deadline.
- `cmd/sql-mcp/main_test.go`: exit codes, stdout purity in stdio, `LISTEN`
  being ignored by stdio, cancellation, a store error in stdio reaching the
  log, serve startup and shutdown with `--data-dir`, `--dsn` databases and
  `--auth-token` wired into serve, listen conflicts and the legacy notice. For
  the admin password: a first start with setup open and a restart with the
  password kept, `ADMIN_TOKEN` closing setup, an unusable password file that
  keeps setup closed, and refusing to start with a short token or a stored
  password that is `AUTH_TOKEN`.
- `internal/routing/routing_test.go`: gateway and fixed-endpoint routing,
  per-call authorization, SSE message endpoints announced under the base
  path, unknown and failed instances, and DSN secrets kept out of tool errors.
- `internal/tokens/*_test.go`: the token store, bootstrap, the header and query
  middleware, and the path middleware (escaped tokens, malformed paths, wrong
  tokens with a valid one in the header or query, revocation and a closed
  store).

Fixtures are created per test in temporary directories; tokens are random per
run. No fixture values are asserted as production constants.
