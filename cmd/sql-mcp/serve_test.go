package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const testDefaultDatabase = "DEFAULT_DB"

// sqliteDSN creates a real SQLite database with a marker row and returns a
// DSN for it. Every test gets its own temporary database; nothing is canned.
func sqliteDSN(t *testing.T, marker string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE marker(value TEXT); INSERT INTO marker VALUES (?)", marker); err != nil {
		t.Fatal(err)
	}
	return "sqlite://" + path
}

// randomToken produces a per-run credential; tests never hardcode secrets.
func randomToken(t *testing.T) string {
	t.Helper()
	return rand.Text()
}

func doRequest(t *testing.T, handler http.Handler, method, path string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func mcpHeaders(token string) map[string]string {
	headers := map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": "2025-03-26",
	}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return headers
}

// mcpClient talks JSON-RPC over the streamable HTTP endpoint of a handler and
// carries the Mcp-Session-Id issued by initialize, like a real client.
type mcpClient struct {
	handler   http.Handler
	path      string
	token     string
	sessionID string
	// version is the protocol version the client speaks; "" means 2025-03-26.
	version string
}

func (c *mcpClient) protocolVersion() string {
	if c.version != "" {
		return c.version
	}
	return "2025-03-26"
}

func (c *mcpClient) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	headers := mcpHeaders(c.token)
	headers["MCP-Protocol-Version"] = c.protocolVersion()
	if c.sessionID != "" {
		headers["Mcp-Session-Id"] = c.sessionID
	}
	recorder := doRequest(t, c.handler, http.MethodPost, c.path, bytes.NewReader(body), headers)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s %s status=%d body=%s", method, c.path, recorder.Code, recorder.Body.String())
	}
	if sessionID := recorder.Header().Get("Mcp-Session-Id"); sessionID != "" {
		c.sessionID = sessionID
	}
	payload := recorder.Body.Bytes()
	if strings.Contains(recorder.Header().Get("Content-Type"), "text/event-stream") {
		payload = firstSSEData(recorder.Body.Bytes())
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("%s: invalid JSON %q: %v", method, payload, err)
	}
	return decoded
}

// firstSSEData returns the payload of the first "data:" line of an SSE body.
func firstSSEData(body []byte) []byte {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 4096), 8<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			return []byte(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	return nil
}

func (c *mcpClient) initialize(t *testing.T) {
	t.Helper()
	response := c.call(t, "initialize", map[string]any{
		"protocolVersion": c.protocolVersion(),
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "cmd-test", "version": "1"},
	})
	if response["error"] != nil || response["result"] == nil {
		t.Fatalf("initialize failed: %v", response)
	}
	if c.sessionID == "" {
		t.Fatal("initialize did not issue an Mcp-Session-Id")
	}
}

// assertMarker queries the fixture's marker table through the "query" tool and
// checks the returned value, which proves the request reached the right pool.
func assertMarker(t *testing.T, client *mcpClient, want string) {
	t.Helper()
	response := client.call(t, "tools/call", map[string]any{
		"name":      "query",
		"arguments": map[string]any{"sql": "SELECT value FROM marker"},
	})
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("query: missing result: %v", response)
	}
	if result["isError"] == true {
		t.Fatalf("query unexpectedly failed: %v", result)
	}
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("query returned no content: %v", result)
	}
	item, _ := content[0].(map[string]any)
	var payload struct {
		Rows [][]any `json:"rows"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(item["text"])), &payload); err != nil {
		t.Fatalf("query payload is not JSON: %v", item["text"])
	}
	if len(payload.Rows) != 1 || len(payload.Rows[0]) != 1 || fmt.Sprint(payload.Rows[0][0]) != want {
		t.Fatalf("expected marker %q, got %v", want, payload.Rows)
	}
}

func initializeBody(t *testing.T) io.Reader {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "cmd-test", "version": "1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(body)
}

// readEndpointEvent reads SSE lines until the endpoint event's data line.
func readEndpointEvent(t *testing.T, body io.Reader) string {
	t.Helper()
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	deadline := make(chan string, 1)
	go func() {
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data:") {
				deadline <- strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				return
			}
		}
		deadline <- ""
	}()
	select {
	case event := <-deadline:
		if event == "" {
			t.Fatal("stream ended before the endpoint event")
		}
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the endpoint event")
		return ""
	}
}

// syncWriter serializes writes to a shared buffer from the goroutines of a
// running server or command.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func TestServeHandlesGracefulShutdown(t *testing.T) {
	handler := newTestManagedHandler(t, "", markerDatabase(t, "app"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	srv.RegisterOnShutdown(handler.endStreams)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	exit := make(chan int, 1)
	go func() { exit <- serveHTTP(ctx, srv, listener, log.New(&logs, "", 0), time.Second) }()

	base := "http://" + listener.Addr().String()
	waitForHealth(t, base)

	// Hold SSE streams open on the unified and a fixed endpoint, with and
	// without a token in the path; shutdown must end them instead of draining
	// for the whole grace period.
	for _, path := range []string{"/sse", "/db/app/sse", "/t/anything/sse", "/t/anything/db/app/sse"} {
		streamResp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer streamResp.Body.Close()
		if streamResp.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d", path, streamResp.StatusCode)
		}
	}

	start := time.Now()
	cancel()
	select {
	case code := <-exit:
		if code != exitOK {
			t.Fatalf("serveHTTP exit code = %d, want %d", code, exitOK)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveHTTP did not shut down promptly")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("shutdown took %s despite the open SSE stream", elapsed)
	}
	// The grace period is short, so a forced close would also finish in time;
	// the log tells the two apart.
	if strings.Contains(logs.String(), "Forcing close") {
		t.Fatalf("the streams were cut off at the deadline instead of ended at shutdown: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "Server stopped") {
		t.Fatalf("missing the final shutdown log line: %q", logs.String())
	}
}

func waitForHealth(t *testing.T, base string) {
	t.Helper()
	client := http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("health endpoint never became ready")
}
