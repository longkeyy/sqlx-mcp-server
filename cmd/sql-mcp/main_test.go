package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/longkeyy/sqlx-mcp-server/internal/instances"
)

// TestMain runs the package's tests from an empty working directory. With
// DATA_DIR unset, run adopts ./data when it already holds instances.sqlite,
// and serve creates ./data, so tests started from cmd/sql-mcp would read and
// leave a management store in the source tree. A developer machine would
// then take different code paths than a fresh CI checkout.
func TestMain(m *testing.M) {
	flag.Parse()
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// Relative profile paths such as -test.cpuprofile=cpu.out resolve against
	// -test.outputdir, or the working directory when it is unset. Keep them in
	// the caller's directory rather than the temporary one removed below.
	if outputDir := flag.Lookup("test.outputdir"); outputDir != nil && outputDir.Value.String() == "" {
		if err := outputDir.Value.Set(wd); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	dir, err := os.MkdirTemp("", "sql-mcp-cmd-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Chdir(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	// Leave the directory first: Windows cannot remove the working directory.
	_ = os.Chdir(wd)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// runResult captures the three streams of one in-process lifecycle.
type runResult struct {
	code   int
	stdout string
	stderr string
}

// lockedBuffer is safe to read while a background goroutine still writes to
// it, which the lifecycle tests rely on while polling stderr.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// runOnce executes run with a finite stdin and returns its captured output.
func runOnce(t *testing.T, args []string, env map[string]string, stdin io.Reader) runResult {
	t.Helper()
	var stdout, stderr lockedBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code := run(ctx, args, env, stdin, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// stdioRequests builds newline-delimited JSON-RPC: initialize, the required
// initialized notification, tools/list and one query against the marker.
func stdioRequests(t *testing.T, query string) io.Reader {
	t.Helper()
	messages := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "cmd-test", "version": "1"},
		}},
		{"jsonrpc": "2.0", "method": "notifications/initialized"},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{
			"name": "query", "arguments": map[string]any{"sql": query},
		}},
	}
	var input bytes.Buffer
	for _, message := range messages {
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		input.Write(encoded)
		input.WriteByte('\n')
	}
	return &input
}

// stdioResponseCount is how many responses the requests from stdioRequests
// get: initialize, tools/list and the query. The notification gets none.
const stdioResponseCount = 3

// runStdioSession runs a stdio server on the requests from stdioRequests and
// keeps its stdin open until all of their responses arrived, as a real client
// does. The server cancels the calls still in flight when its input ends, so a
// script that ends the input right after the last request can lose the answer
// to a slow call.
func runStdioSession(t *testing.T, args []string, env map[string]string, query string) runResult {
	t.Helper()
	return runStdioMessages(t, args, env, stdioRequests(t, query), stdioResponseCount)
}

// modernStdioRequests builds the 2026-07-28 counterpart of stdioRequests: no
// initialize and no initialized notification, every request carries the
// protocol version, the client and its capabilities in params._meta.
func modernStdioRequests(t *testing.T, query string) io.Reader {
	t.Helper()
	meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "cmd-test", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	messages := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "server/discover", "params": map[string]any{"_meta": meta}},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{"_meta": meta}},
		{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": map[string]any{
			"name": "query", "arguments": map[string]any{"sql": query}, "_meta": meta,
		}},
	}
	var input bytes.Buffer
	for _, message := range messages {
		encoded, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		input.Write(encoded)
		input.WriteByte('\n')
	}
	return &input
}

// runStdioMessages runs a stdio server on the given requests and keeps its
// stdin open until the wanted number of responses arrived.
func runStdioMessages(t *testing.T, args []string, env map[string]string, requests io.Reader, wantResponses int) runResult {
	t.Helper()
	stdin, input := io.Pipe()
	var stdout, stderr lockedBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	finished := make(chan int, 1)
	go func() {
		code := run(ctx, args, env, stdin, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
		// Unblock the writer below when run ends before it read everything.
		_ = stdin.Close()
		finished <- code
	}()
	go func() { _, _ = io.Copy(input, requests) }()

	code, ended := 0, false
	for deadline := time.Now().Add(15 * time.Second); !ended && countStdioResponses(stdout.String()) < wantResponses; {
		if time.Now().After(deadline) {
			t.Fatalf("got %d of %d stdio responses (stderr=%s)", countStdioResponses(stdout.String()), wantResponses, stderr.String())
		}
		select {
		case code = <-finished:
			ended = true
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !ended {
		_ = input.Close() // the client is done: end of input
		select {
		case code = <-finished:
		case <-time.After(15 * time.Second):
			t.Fatalf("run did not return after its input ended (stderr=%s)", stderr.String())
		}
	}
	return runResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// countStdioResponses counts the complete stdout lines that answer a request.
func countStdioResponses(stdout string) int {
	count := 0
	lines := strings.Split(stdout, "\n")
	for _, line := range lines[:len(lines)-1] { // the last piece is not a complete line
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal([]byte(line), &message) == nil && len(message.ID) > 0 && message.Method == "" {
			count++
		}
	}
	return count
}

// parseStdioResponses decodes every stdout line and fails if any line is not
// JSON-RPC 2.0, which enforces that logs never share stdout in stdio mode.
func parseStdioResponses(t *testing.T, stdout string) map[float64]map[string]any {
	t.Helper()
	responses := map[float64]map[string]any{}
	scanner := bufio.NewScanner(strings.NewReader(stdout))
	scanner.Buffer(make([]byte, 4096), 8<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var message map[string]any
		if err := json.Unmarshal([]byte(line), &message); err != nil {
			t.Fatalf("stdout line is not JSON-RPC: %q: %v", line, err)
		}
		if message["jsonrpc"] != "2.0" {
			t.Fatalf("stdout line is not JSON-RPC 2.0: %q", line)
		}
		if id, ok := message["id"].(float64); ok {
			responses[id] = message
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return responses
}

func TestRunHelpExitsZeroWithUsage(t *testing.T) {
	result := runOnce(t, []string{"help"}, nil, nil)
	if result.code != exitOK {
		t.Fatalf("help exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
	}
	if !strings.Contains(result.stdout, "sql-mcp serve") || !strings.Contains(result.stdout, "--data-dir") {
		t.Fatalf("usage missing from stdout: %q", result.stdout)
	}
}

func TestRunUsageErrorsExitTwo(t *testing.T) {
	t.Chdir(t.TempDir()) // Usage failures must not depend on a local persisted management store.
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "unknown command", args: []string{"bogus"}},
		{name: "stdio without dsn", args: []string{"stdio"}},
		{name: "unknown default", args: []string{"serve"}, env: map[string]string{testDefaultDatabase: "missing"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runOnce(t, tc.args, tc.env, nil)
			if result.code != exitUsage {
				t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitUsage, result.stderr)
			}
			if !strings.Contains(result.stderr, "Configuration error") {
				t.Fatalf("expected a configuration error on stderr, got %q", result.stderr)
			}
			if result.stdout != "" {
				t.Fatalf("diagnostics must not reach stdout in error paths: %q", result.stdout)
			}
		})
	}
}

func TestRunDataDirFileIsUsageError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := runOnce(t, []string{"serve", "--dsn", sqliteDSN(t, "x"), "--data-dir", file}, nil, nil)
	if result.code != exitUsage {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitUsage, result.stderr)
	}
	if !strings.Contains(result.stderr, "data directory") && !strings.Contains(result.stderr, "not a directory") {
		t.Fatalf("expected a data dir error, got %q", result.stderr)
	}
}

func TestRunStdioWithStaticDSN(t *testing.T) {
	result := runStdioSession(t, []string{"stdio", "--dsn", sqliteDSN(t, "stdio-marker")}, nil, "SELECT value FROM marker")
	if result.code != exitOK {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
	}

	responses := parseStdioResponses(t, result.stdout)
	if responses[1]["result"] == nil {
		t.Fatalf("initialize response missing: %v", responses[1])
	}
	if responses[2]["result"] == nil {
		t.Fatalf("tools/list response missing: %v", responses[2])
	}
	call, _ := responses[3]["result"].(map[string]any)
	content, _ := call["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("tools/call response missing content: %v", responses[3])
	}
	item, _ := content[0].(map[string]any)
	if !strings.Contains(strings.Join(strings.Fields(strings.TrimSpace(stringOf(item["text"]))), " "), "stdio-marker") {
		t.Fatalf("query did not return the fixture marker: %v", item["text"])
	}
	if !strings.Contains(result.stderr, "stdio") {
		t.Fatalf("expected a stdio notice on stderr, got %q", result.stderr)
	}
	if strings.Contains(result.stderr, "Using data directory") {
		t.Fatalf("static stdio opened a management store: %q", result.stderr)
	}
}

// stdio answers 2026-07-28 requests as well: no handshake, the protocol
// version in each request's _meta.
func TestRunStdioServesTheModernProtocol(t *testing.T) {
	result := runStdioMessages(t, []string{"stdio", "--dsn", sqliteDSN(t, "stdio-marker")}, nil,
		modernStdioRequests(t, "SELECT value FROM marker"), 3)
	if result.code != exitOK {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
	}

	responses := parseStdioResponses(t, result.stdout)
	discovered, _ := responses[1]["result"].(map[string]any)
	if versions := fmt.Sprint(discovered["supportedVersions"]); !strings.Contains(versions, "2026-07-28") {
		t.Fatalf("server/discover = %v, want 2026-07-28 among the supported versions", responses[1])
	}
	listed, _ := responses[2]["result"].(map[string]any)
	if tools, _ := listed["tools"].([]any); len(tools) == 0 {
		t.Fatalf("tools/list = %v, want tools", responses[2])
	}
	if text := toolText(responses, 3); !strings.Contains(text, "stdio-marker") {
		t.Fatalf("query = %v, want the fixture marker", responses[3])
	}
}

func stringOf(value any) string {
	text, _ := value.(string)
	return text
}

// toolText returns the first text content of the tools/call response with
// the given id, or "" when it has none.
func toolText(responses map[float64]map[string]any, id float64) string {
	call, _ := responses[id]["result"].(map[string]any)
	content, _ := call["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	item, _ := content[0].(map[string]any)
	return stringOf(item["text"])
}

// listedDescriptions maps tool names to descriptions from the tools/list
// response that stdioRequests sends with id 2.
func listedDescriptions(responses map[float64]map[string]any) map[string]string {
	list, _ := responses[2]["result"].(map[string]any)
	tools, _ := list["tools"].([]any)
	descriptions := make(map[string]string, len(tools))
	for _, tool := range tools {
		entry, _ := tool.(map[string]any)
		descriptions[stringOf(entry["name"])] = stringOf(entry["description"])
	}
	return descriptions
}

// With DATA_DIR unset, run adopts ./data once it holds a management store, so
// a binary started from its install directory finds its instances. Plain
// stdio then serves the store's default instance, but a static --dsn still
// takes precedence over it.
func TestRunAdoptsLocalDataDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	saveDefaultInstance(t, "data", "prod", sqliteDSN(t, "stored-marker"))

	cases := []struct {
		name   string
		args   []string
		marker string
	}{
		{"stored default", []string{"stdio"}, "stored-marker"},
		{"static dsn wins", []string{"stdio", "--dsn", sqliteDSN(t, "static-marker")}, "static-marker"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runStdioSession(t, tc.args, nil, "SELECT value FROM marker")
			if result.code != exitOK {
				t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
			}
			if !strings.Contains(result.stderr, "Using data directory") {
				t.Fatalf("expected ./data to be adopted, got %q", result.stderr)
			}
			if text := toolText(parseStdioResponses(t, result.stdout), 3); !strings.Contains(text, tc.marker) {
				t.Fatalf("query returned %q, want the database holding %s", text, tc.marker)
			}
		})
	}
}

// saveDefaultInstance stores an instance in the management store under
// dataDir through the management API and makes it the default.
func saveDefaultInstance(t *testing.T, dataDir, id, dsn string) {
	t.Helper()
	store, err := instances.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path string
		body         map[string]string
		want         int
	}{
		{http.MethodPost, "/api/instances", map[string]string{"id": id, "dsn": dsn}, http.StatusCreated},
		{http.MethodPut, "/api/settings/default", map[string]string{"instance": id}, http.StatusOK},
	}
	for _, r := range requests {
		body, err := json.Marshal(r.body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(r.method, r.path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		store.Handler().ServeHTTP(res, req)
		if res.Code != r.want {
			t.Fatalf("%s %s: status %d, want %d: %s", r.method, r.path, res.Code, r.want, res.Body)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

// Managed stdio serves one registry instance through the fixed-instance
// server, so every tool description names the bound database and dialect.
// This instance comes from the environment; TestRunAdoptsLocalDataDirectory
// covers one saved in the store.
func TestRunStdioServesManagedInstance(t *testing.T) {
	env := map[string]string{"DB_LOCAL_URL": sqliteDSN(t, "managed-marker")}
	result := runStdioSession(t, []string{"stdio", "--instance", "local", "--data-dir", t.TempDir()}, env, "SELECT value FROM marker")
	if result.code != exitOK {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
	}

	responses := parseStdioResponses(t, result.stdout)
	descriptions := listedDescriptions(responses)
	const bound = " Current database instance: local; database: main (SQLite)."
	for _, name := range []string{"query", "execute", "list_objects", "describe_object"} {
		if !strings.HasSuffix(descriptions[name], bound) {
			t.Errorf("%s description does not name the bound database: %q", name, descriptions[name])
		}
	}
	if text := toolText(responses, 3); !strings.Contains(text, "managed-marker") {
		t.Fatalf("query did not reach the managed instance: %q", text)
	}
}

func TestRunStdioRejectsUnknownManagedInstance(t *testing.T) {
	env := map[string]string{"DB_LOCAL_URL": sqliteDSN(t, "unused")}
	result := runOnce(t, []string{"stdio", "--instance", "missing", "--data-dir", t.TempDir()}, env, nil)
	if result.code != exitRuntime {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitRuntime, result.stderr)
	}
	if !strings.Contains(result.stderr, `Unknown instance "missing"`) {
		t.Fatalf("expected an unknown instance error, got %q", result.stderr)
	}
	if result.stdout != "" {
		t.Fatalf("diagnostics must not reach stdout: %q", result.stdout)
	}
}

// A store error while reading the default instance must reach the log; the
// process used to exit 1 without saying why. A cancelled context makes the
// lookup fail without touching the store files.
func TestRunStdioLogsDefaultInstanceLookupFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr lockedBuffer
	code := run(ctx, []string{"stdio", "--data-dir", t.TempDir()}, nil, nil, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
	if code != exitRuntime {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", code, exitRuntime, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cannot read the default instance: context canceled") {
		t.Fatalf("expected the lookup failure in the log, got %q", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("diagnostics must not reach stdout: %q", stdout.String())
	}
}

func TestRunStdioIgnoresListener(t *testing.T) {
	// A LISTEN value that cannot be bound proves stdio never opens a port.
	result := runOnce(t, []string{"stdio", "--dsn", sqliteDSN(t, "ignore-listen")}, map[string]string{
		"LISTEN": "127.0.0.1:not-a-port",
	}, stdioRequests(t, "SELECT 1"))
	if result.code != exitOK {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitOK, result.stderr)
	}
	if strings.Contains(result.stderr, "http://") || strings.Contains(result.stderr, "cannot listen") {
		t.Fatalf("stdio must not start an HTTP listener, got %q", result.stderr)
	}
}

func TestRunStdioStopsOnContextCancel(t *testing.T) {
	stdinReader, stdinWriter := io.Pipe()
	t.Cleanup(func() { stdinWriter.Close() })

	var stdout, stderr lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dsn := sqliteDSN(t, "cancel-marker")
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"stdio", "--dsn", dsn}, nil,
			stdinReader, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
	}()

	waitForText(t, &stderr, "Serving database")
	cancel()
	select {
	case code := <-exit:
		if code != exitOK {
			t.Fatalf("exit code=%d, want %d (stderr=%s)", code, exitOK, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stdio did not stop after the context was cancelled")
	}
	if stdout.Len() != 0 {
		t.Fatalf("cancellation must not write to stdout: %q", stdout.String())
	}
}

func TestRunSuccessfulConfigFailureExitsOne(t *testing.T) {
	// The configuration parses, but opening the database fails at startup.
	result := runOnce(t, []string{"stdio", "--dsn", "bogus://unreachable"}, nil, nil)
	if result.code != exitRuntime {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitRuntime, result.stderr)
	}
	if !strings.Contains(result.stderr, "Startup error") {
		t.Fatalf("expected a startup error, got %q", result.stderr)
	}
}

func TestRunServeServesAndShutsDown(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	dsn := sqliteDSN(t, "serve-marker")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr lockedBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"serve", "--listen", "127.0.0.1:0", "--dsn", dsn, "--data-dir", dataDir}, nil,
			nil, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
	}()

	base := waitForServeAddress(t, &stderr)
	waitForHealth(t, base)

	// The unified gateway answers MCP on /mcp.
	resp, err := http.Post(base+"/mcp", "application/json", initializeBody(t))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/mcp status=%d", resp.StatusCode)
	}

	info, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("data dir was not created: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("data dir permissions are %o, want owner-only", perm)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "instances.sqlite")); err != nil {
		t.Fatalf("persistent store not created: %v", err)
	}

	cancel()
	select {
	case code := <-exit:
		if code != exitOK {
			t.Fatalf("exit code=%d, want %d (stderr=%s)", code, exitOK, stderr.String())
		}
	case <-time.After(shutdownTimeout + 5*time.Second):
		t.Fatal("serve did not shut down")
	}
	if stdout.Len() != 0 {
		t.Fatalf("serve must not write to stdout: %q", stdout.String())
	}
}

// TestRunServeWiresDatabasesAndLegacyToken starts the real command: databases
// from flags and the environment must be reachable as instances, and the
// legacy AUTH_TOKEN (here --auth-token) must protect the MCP routes.
func TestRunServeWiresDatabasesAndLegacyToken(t *testing.T) {
	token := randomToken(t)
	server, _, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--dsn", sqliteDSN(t, "wired-marker"),
		"--auth-token", token, "--data-dir", t.TempDir()}, nil)

	if resp := doRequest(t, server, http.MethodPost, "/mcp", initializeBody(t), mcpHeaders("")); resp.Code != http.StatusUnauthorized {
		t.Fatalf("/mcp without the token status=%d, want 401", resp.Code)
	}
	client := &mcpClient{handler: server, path: "/db/default/mcp", token: token}
	client.initialize(t)
	assertMarker(t, client, "wired-marker")

	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// startServe runs the command with args and env in the background and waits
// until it serves. It returns the running server, its stderr, and stop, which
// shuts the server down and returns the exit code. The server is stopped when
// the test ends if stop was not called.
func startServe(t *testing.T, args []string, env map[string]string) (liveServer, *lockedBuffer, func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, args, env, nil, stdout, stderr)
	}()
	var once sync.Once
	code := -1
	stop := func() int {
		once.Do(func() {
			cancel()
			select {
			case code = <-exit:
			case <-time.After(shutdownTimeout + 5*time.Second):
				t.Errorf("serve did not shut down; stderr=%s", stderr.String())
			}
		})
		return code
	}
	t.Cleanup(func() { stop() })

	base := waitForServeAddress(t, stderr)
	waitForHealth(t, base)
	return liveServer(base), stderr, stop
}

// adminStatus is the status of GET /api/tokens on server with the given
// bearer token, or with no credentials when token is "".
func adminStatus(t *testing.T, server http.Handler, token string) int {
	t.Helper()
	headers := map[string]string{}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return doRequest(t, server, http.MethodGet, "/api/tokens", nil, headers).Code
}

// apiCall sends one request to server. A body, when there is one, is JSON.
func apiCall(t *testing.T, server http.Handler, method, path, body, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	headers := map[string]string{}
	if body != "" {
		headers["Content-Type"] = "application/json"
	}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return doRequest(t, server, method, path, strings.NewReader(body), headers)
}

// fields decodes the JSON object that resp holds.
func fields(t *testing.T, resp *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &m); err != nil {
		t.Fatalf("status=%d, the body %q is not a JSON object: %v", resp.Code, resp.Body.String(), err)
	}
	return m
}

// adminSignIn posts the password to path, which is /api/admin/setup or
// /api/admin/login, and returns the session it is given in exchange.
func adminSignIn(t *testing.T, server http.Handler, path, password string, wantStatus int) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password})
	resp := apiCall(t, server, http.MethodPost, path, string(body), "")
	if resp.Code != wantStatus {
		t.Fatalf("POST %s status=%d, want %d (body=%s)", path, resp.Code, wantStatus, resp.Body.String())
	}
	token, _ := fields(t, resp)["token"].(string)
	if token == "" {
		t.Fatalf("POST %s returned no session token: %s", path, resp.Body.String())
	}
	return token
}

// adminState is what GET /api/admin/status tells the page: whether to ask for a
// new password or for the one that is set, and whether a password file exists.
func adminState(t *testing.T, server http.Handler) (state string, password bool) {
	t.Helper()
	resp := apiCall(t, server, http.MethodGet, "/api/admin/status", "", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/status status=%d body=%s", resp.Code, resp.Body.String())
	}
	got := fields(t, resp)
	state, _ = got["state"].(string)
	password, _ = got["password"].(bool)
	return state, password
}

const (
	passwordFile    = "admin-password.hash"
	legacyTokenName = "admin-token"
)

// TestRunServeAsksTheFirstVisitorForAPassword starts serve with nothing
// configured: it generates no token and writes no file, the first visitor
// chooses the password, only a hash of it is kept, and after a restart the
// password signs in again and the old session does not.
func TestRunServeAsksTheFirstVisitorForAPassword(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	args := []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}
	password := randomToken(t)

	server, stderr, stop := startServe(t, args, nil)
	if log := stderr.String(); !strings.Contains(log, "Admin password: not set yet") || strings.Contains(log, "Warning") {
		t.Fatalf("the startup log must say that no password is set, and warn about nothing: %q", log)
	}
	for _, name := range []string{passwordFile, legacyTokenName} {
		if _, err := os.Lstat(filepath.Join(dataDir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("serve wrote %s before anyone set a password (err=%v)", name, err)
		}
	}
	if state, set := adminState(t, server); state != "setup" || set {
		t.Fatalf("status = %q, password %v; want setup and no password", state, set)
	}
	if code := adminStatus(t, server, ""); code != http.StatusUnauthorized {
		t.Fatalf("/api/tokens without credentials status=%d, want 401", code)
	}

	session := adminSignIn(t, server, "/api/admin/setup", password, http.StatusCreated)
	if code := adminStatus(t, server, session); code != http.StatusOK {
		t.Fatalf("/api/tokens with the session from setup status=%d, want 200", code)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("password file: err=%v, want a file with mode 0600", err)
	}
	if hash, err := os.ReadFile(path); err != nil || !strings.HasPrefix(string(hash), "$argon2id$v=19$") || strings.Contains(string(hash), password) {
		t.Fatalf("the password file must hold an argon2id hash and not the password (err=%v)", err)
	}
	if log := stderr.String(); !strings.Contains(log, "Admin password set by a request from 127.0.0.1") || strings.Contains(log, password) || strings.Contains(log, session) {
		t.Fatalf("the log must say that the password was set, and hold neither it nor the session: %q", log)
	}
	if state, set := adminState(t, server); state != "ready" || !set {
		t.Fatalf("status after setup = %q, password %v; want ready and a password", state, set)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}

	server, stderr, stop = startServe(t, args, nil)
	if log := stderr.String(); !strings.Contains(log, "Admin password: set ("+path+")") || strings.Contains(log, "Warning") {
		t.Fatalf("the restart log must name the password file, and warn about nothing: %q", log)
	}
	if code := adminStatus(t, server, session); code != http.StatusUnauthorized {
		t.Fatalf("a session from before the restart status=%d, want 401", code)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/login", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("login with another password status=%d, want 401", resp.Code)
	}
	again := adminSignIn(t, server, "/api/admin/login", password, http.StatusOK)
	if code := adminStatus(t, server, again); code != http.StatusOK {
		t.Fatalf("/api/tokens with the session from login status=%d, want 200", code)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusConflict {
		t.Fatalf("setup after a password is set status=%d, want 409", resp.Code)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// TestRunServeUsesTheConfiguredAdminToken sets ADMIN_TOKEN: that token opens
// the API and signs in, nobody can choose a password, nothing is written, and
// the log does not print the token.
func TestRunServeUsesTheConfiguredAdminToken(t *testing.T) {
	dataDir := t.TempDir()
	token := randomToken(t)
	server, stderr, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir},
		map[string]string{"ADMIN_TOKEN": token})

	if code := adminStatus(t, server, token); code != http.StatusOK {
		t.Fatalf("/api/tokens with ADMIN_TOKEN status=%d, want 200", code)
	}
	if code := adminStatus(t, server, randomToken(t)); code != http.StatusUnauthorized {
		t.Fatalf("/api/tokens with another token status=%d, want 401", code)
	}
	if state, set := adminState(t, server); state != "ready" || set {
		t.Fatalf("status = %q, password %v; want ready and no password: the token signs in", state, set)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusConflict {
		t.Fatalf("setup with ADMIN_TOKEN configured status=%d, want 409", resp.Code)
	}
	session := adminSignIn(t, server, "/api/admin/login", token, http.StatusOK)
	if code := adminStatus(t, server, session); code != http.StatusOK {
		t.Fatalf("/api/tokens with the session of ADMIN_TOKEN status=%d, want 200", code)
	}
	for _, name := range []string{passwordFile, legacyTokenName} {
		if _, err := os.Lstat(filepath.Join(dataDir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a configured admin token must not write %s (err=%v)", name, err)
		}
	}
	if log := stderr.String(); !strings.Contains(log, "Admin token: from ADMIN_TOKEN or --admin-token") ||
		!strings.Contains(log, "Admin password: none") || strings.Contains(log, token) || strings.Contains(log, session) {
		t.Fatalf("startup log must name the setting and not the token: %q", log)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// TestRunServeIgnoresTheTokenFileOfEarlierVersions checks that an admin-token
// file left in the data directory opens nothing, is neither changed nor
// replaced, and is mentioned in the log: as a warning while the first visitor
// can still choose the password, as a note after.
func TestRunServeIgnoresTheTokenFileOfEarlierVersions(t *testing.T) {
	dataDir := t.TempDir()
	legacy := filepath.Join(dataDir, legacyTokenName)
	old := "sqladmin_" + strings.Repeat("0123456789abcdef", 4)
	if err := os.WriteFile(legacy, []byte(old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}

	server, stderr, stop := startServe(t, args, nil)
	if code := adminStatus(t, server, old); code != http.StatusUnauthorized {
		t.Fatalf("/api/tokens with the token of the old file status=%d, want 401", code)
	}
	if state, _ := adminState(t, server); state != "setup" {
		t.Fatalf("status = %q, want setup: the old file is no credential", state)
	}
	if log := stderr.String(); !strings.Contains(log, "Warning: "+legacy+" is not read any more") || strings.Contains(log, old) {
		t.Fatalf("the log must warn about the old file, and not print its token: %q", log)
	}
	adminSignIn(t, server, "/api/admin/setup", randomToken(t), http.StatusCreated)
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}

	_, stderr, stop = startServe(t, args, nil)
	if log := stderr.String(); !strings.Contains(log, legacy+" is not read any more") || strings.Contains(log, "Warning") || strings.Contains(log, old) {
		t.Fatalf("with a password set the old file is a note, not a warning: %q", log)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
	if got, err := os.ReadFile(legacy); err != nil || string(got) != old+"\n" {
		t.Fatalf("serve changed the old token file (err=%v)", err)
	}
}

// TestRunServeRefusesAPasswordThatIsTheMCPToken chooses a password and then
// makes AUTH_TOKEN the same value: serve does not start, because every MCP
// client could then sign in to the management UI. Choosing such a password in
// the first place is refused as well.
func TestRunServeRefusesAPasswordThatIsTheMCPToken(t *testing.T) {
	token := randomToken(t)
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	args := []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}

	server, _, stop := startServe(t, append(args, "--auth-token", token), nil)
	resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+token+`"}`, "")
	if msg, _ := fields(t, resp)["error"].(string); resp.Code != http.StatusBadRequest || !strings.Contains(msg, "AUTH_TOKEN") || strings.Contains(msg, token) {
		t.Fatalf("setup with the MCP token as the password: status=%d body=%s; want 400 naming AUTH_TOKEN", resp.Code, resp.Body.String())
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}

	// Chosen while AUTH_TOKEN was something else.
	server, _, stop = startServe(t, args, nil)
	adminSignIn(t, server, "/api/admin/setup", token, http.StatusCreated)
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}

	result := runOnce(t, append(args, "--auth-token", token), nil, nil)
	if result.code != exitRuntime {
		t.Fatalf("exit=%d, want %d (stderr=%q)", result.code, exitRuntime, result.stderr)
	}
	if !strings.Contains(result.stderr, "Startup error: admin password:") || !strings.Contains(result.stderr, path) ||
		!strings.Contains(result.stderr, "AUTH_TOKEN") || strings.Contains(result.stderr, token) {
		t.Fatalf("stderr must name the file and AUTH_TOKEN, and not the token: %q", result.stderr)
	}
	if strings.Contains(result.stderr, "on http://") {
		t.Fatalf("serve listened although MCP clients could manage it: %q", result.stderr)
	}
}

// TestRunServePassesAllowedHostsToTheSetupCheck shows that the names in
// ALLOWED_HOSTS, which the MCP routes already accept, may also be used to open
// the page that chooses the password. A password that is too short stands for a
// request that was let in: it is refused for its length, 400, where a refused
// Host is 403.
func TestRunServePassesAllowedHostsToTheSetupCheck(t *testing.T) {
	server, _, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", t.TempDir(), "--allowed-hosts", "nas.lan"}, nil)
	setupBy := func(host string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, string(server)+"/api/admin/setup", strings.NewReader(`{"password":"short"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if code := setupBy("nas.lan:8088"); code != http.StatusBadRequest {
		t.Errorf("setup by a name in ALLOWED_HOSTS status=%d, want 400", code)
	}
	if code := setupBy("evil.example"); code != http.StatusForbidden {
		t.Errorf("setup by another name status=%d, want 403", code)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

func TestRunServeRefusesAShortAdminToken(t *testing.T) {
	short := "short-admin"
	result := runOnce(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", t.TempDir(), "--admin-token", short}, nil, nil)
	if result.code != exitUsage || !strings.Contains(result.stderr, "Configuration error") || strings.Contains(result.stderr, short) {
		t.Fatalf("short --admin-token: exit=%d stderr=%q, want a configuration error without the token", result.code, result.stderr)
	}
}

// TestRunServeKeepsAnUnusablePasswordFileClosed puts something at the path of
// the password file that is no hash. serve still starts, so that the file can
// be fixed or deleted, but nothing signs in with a password, and the first
// visitor does not get to choose one: that would hand the server to whoever
// arrives first. The file is left as it is.
func TestRunServeKeepsAnUnusablePasswordFileClosed(t *testing.T) {
	for name, prepare := range map[string]func(path string) error{
		"damaged file": func(path string) error { return os.WriteFile(path, []byte("not a hash\n"), 0o600) },
		"empty file":   func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"directory":    func(path string) error { return os.Mkdir(path, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			path := filepath.Join(dataDir, passwordFile)
			if err := prepare(path); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			server, stderr, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}, nil)

			if log := stderr.String(); !strings.Contains(log, "Warning: admin password: ") || !strings.Contains(log, path) {
				t.Fatalf("the log must warn about the file and name it: %q", log)
			}
			if state, set := adminState(t, server); state != "ready" || !set {
				t.Fatalf("status = %q, password %v; want ready: setup must stay closed", state, set)
			}
			if resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusConflict {
				t.Fatalf("setup over an unusable file status=%d, want 409", resp.Code)
			}
			resp := apiCall(t, server, http.MethodPost, "/api/admin/login", `{"password":"`+randomToken(t)+`"}`, "")
			if msg, _ := fields(t, resp)["error"].(string); resp.Code != http.StatusInternalServerError || strings.Contains(msg, dataDir) {
				t.Fatalf("login status=%d body=%s; want 500 that does not name the directory", resp.Code, resp.Body.String())
			}
			if code := stop(); code != exitOK {
				t.Fatalf("exit code=%d, want %d", code, exitOK)
			}
			if info, err := os.Lstat(path); err != nil || info.IsDir() != (name == "directory") {
				t.Fatalf("serve replaced the unusable file (err=%v)", err)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Fatalf("serve changed the unusable file: %q", after)
			}
		})
	}
}

// liveServer forwards each request to a running server at its base URL, so
// doRequest and mcpClient can drive the process that run started.
type liveServer string

func (base liveServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, string(base)+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for key, values := range resp.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func TestRunServeListenConflictExitsOne(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()

	result := runOnce(t, []string{"serve", "--listen", blocker.Addr().String(), "--dsn", sqliteDSN(t, "conflict"), "--data-dir", t.TempDir()}, nil, nil)
	if result.code != exitRuntime {
		t.Fatalf("exit code=%d, want %d (stderr=%s)", result.code, exitRuntime, result.stderr)
	}
	if !strings.Contains(result.stderr, "cannot listen") {
		t.Fatalf("expected a listen error, got %q", result.stderr)
	}
}

func TestRunLegacyHTTPServesWithNotice(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr lockedBuffer
	dsn := sqliteDSN(t, "legacy-marker")
	dataDir := t.TempDir()
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"--listen", "127.0.0.1:0", "--dsn", dsn, "--data-dir", dataDir}, nil,
			nil, &syncWriter{w: &stdout}, &syncWriter{w: &stderr})
	}()

	base := waitForServeAddress(t, &stderr)
	waitForHealth(t, base)
	if !strings.Contains(stderr.String(), "Notice:") {
		t.Fatalf("legacy startup should print a migration notice, got %q", stderr.String())
	}

	cancel()
	select {
	case code := <-exit:
		if code != exitOK {
			t.Fatalf("exit code=%d, want %d", code, exitOK)
		}
	case <-time.After(shutdownTimeout + 5*time.Second):
		t.Fatal("legacy serve did not shut down")
	}
}

// waitForServeAddress reads stderr until the startup line reports the bound
// address and returns its base URL.
func waitForServeAddress(t *testing.T, stderr *lockedBuffer) string {
	t.Helper()
	waitForText(t, stderr, "on http://")
	text := stderr.String()
	marker := "on http://"
	start := strings.Index(text, marker)
	if start < 0 {
		t.Fatalf("startup line missing: %q", text)
	}
	rest := text[start+len(marker):]
	end := strings.IndexAny(rest, " \n")
	if end < 0 {
		t.Fatalf("startup line has no address terminator: %q", text)
	}
	return "http://" + rest[:end]
}

func waitForText(t *testing.T, buffer *lockedBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buffer.String(), want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q; stderr=%q", want, buffer.String())
}
