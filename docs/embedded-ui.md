# Embedded management UI

Build with `cd web && npm ci && npm run build`, then build the Go binary. Assets are committed in internal/webui/assets so ordinary Go builds also work. CI rebuilds the bundle with Node 24 and fails when the committed assets differ, so commit the rebuilt assets with every change under `web/`. Node is only needed to build and test the UI, not to run the server. Mount webui.Handler() at `/`; mount management `/api/` handlers separately first. UI navigation supports `/instances` and `/tokens` without runtime CDN access.

The interface manages instances, connection tests, defaults, metadata browsing, token creation and revocation. DSNs are write-only and an empty edit preserves the stored connection. MCP tokens appear only after creation and are not persisted by the frontend. The admin token is different: `web/src/adminApi.mjs` sends it as a Bearer header on every `/api` call, asks for it when the API answers 401 (one prompt for all requests that fail together, then retries them), and keeps it in local storage until **Sign out**, or in memory until the page closes when storage refuses the write. A token with characters a browser cannot send in a header is refused in the prompt, with a hint. **Sign out** also drops the replies to requests still in flight, so nothing loaded with the old token comes back on screen. The token never goes into a URL. SQL execution and row previews are intentionally absent. Metadata naming groups can be expanded and pages followed.

Module browser acceptance uses mocked API responses with actual embedded assets. Full application acceptance must mount the real instance, metadata and token APIs. Backend administrative origin protections remain required.

## Connection form

Choose a database type to use its default port, then enter host, credentials and database. SQLite offers a server file path or ephemeral memory database. Pasting a URL-style DSN populates the fields; extra query parameters are retained. Fields and the plaintext DSN stay synchronized automatically; there is no separate generation step. Credentials and database path components are percent-encoded. Blank instance names receive type/user/port/random suffix, or SQLite filename/suffix. A stable random ID is populated and can be edited only before creation.

Existing connections are never fetched with credentials. Editing keeps the entire connection unchanged unless Replace Connection is enabled. Replacement supplies a complete new connection; a blank password is an empty new password, not reuse of the old password.

Unit tests: `cd web && npm test` runs every `src/*.test.mjs` with the Node test runner, in CI as well. Dedicated browser contract: `web/tests/connection.spec.mjs` (Playwright, BASE_URL pointing at the embedded UI, and ADMIN_TOKEN set to the server's admin token for the real-backend case); it is not part of CI.

Connection fields now update the plaintext DSN immediately; edits to the DSN reverse-fill fields. Partial invalid text stays visible and disables save/test until corrected. Common parameter tags are mutually exclusive per key; “default” removes that key, retaining unrelated parameters. Parameters use `&` between `key=value` pairs and percent encoding within values, not spaces or commas as separators. Suggested usernames/database names are editable common suggestions, never a promise about server configuration; passwords are never suggested.

The form can test a draft via `POST /api/connection/test` without saving. Editing retained connections tests the saved instance endpoint without exposing credentials. Results are cleared when the connection changes and stale asynchronous responses are ignored. Failed connection tests do not prevent saving a syntactically valid configuration.
