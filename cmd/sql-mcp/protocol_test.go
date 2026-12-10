package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// modernProtocol is the protocol version without a handshake: no initialize and
// no session. Every request carries the version, the client's identity and
// capabilities in params._meta, and repeats its method, and for tools/call the
// tool, in the Mcp-Method and Mcp-Name headers so a gateway can route a request
// without reading its body.
const modernProtocol = "2026-07-28"

// headerMismatch is the JSON-RPC code of a request whose headers disagree with
// its body; the HTTP status is 400.
const headerMismatch = -32020

// modernClient posts 2026-07-28 requests to one endpoint of a handler.
type modernClient struct {
	handler http.Handler
	path    string
	token   string
	nextID  int
}

// post sends one request. override replaces headers by name; "" removes one.
func (c *modernClient) post(t *testing.T, method string, params map[string]any, override map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	merged := map[string]any{"_meta": map[string]any{
		"io.modelcontextprotocol/protocolVersion":    modernProtocol,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "cmd-test", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}}
	for key, value := range params {
		merged[key] = value
	}
	c.nextID++
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method, "params": merged})
	if err != nil {
		t.Fatal(err)
	}
	headers := mcpHeaders(c.token)
	headers["MCP-Protocol-Version"] = modernProtocol
	headers["Mcp-Method"] = method
	if name, ok := params["name"].(string); ok {
		headers["Mcp-Name"] = name
	}
	for key, value := range override {
		if value == "" {
			delete(headers, key)
		} else {
			headers[key] = value
		}
	}
	return doRequest(t, c.handler, http.MethodPost, c.path, bytes.NewReader(body), headers)
}

// call sends one request that is expected to be answered with 200.
func (c *modernClient) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	arguments, _ := params.(map[string]any)
	recorder := c.post(t, method, arguments, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s %s status=%d body=%s", method, c.path, recorder.Code, recorder.Body.String())
	}
	if session := recorder.Header().Get("Mcp-Session-Id"); session != "" {
		t.Fatalf("%s %s: a session-less protocol issued the session %q", method, c.path, session)
	}
	return decodeRPC(t, recorder)
}

// decodeRPC decodes the JSON-RPC message of a response, sent plain or as the
// first event of a stream.
func decodeRPC(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	payload := recorder.Body.Bytes()
	if strings.Contains(recorder.Header().Get("Content-Type"), "text/event-stream") {
		payload = firstSSEData(payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("invalid JSON-RPC %q: %v", recorder.Body.String(), err)
	}
	return decoded
}

func rpcErrorCode(response map[string]any) float64 {
	failure, _ := response["error"].(map[string]any)
	code, _ := failure["code"].(float64)
	return code
}

// toolNames returns the names tools/list shows the client.
func toolNames(t *testing.T, client rpcCaller) []string {
	t.Helper()
	response := client.call(t, "tools/list", map[string]any{})
	result, _ := response["result"].(map[string]any)
	tools, _ := result["tools"].([]any)
	var names []string
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		names = append(names, fmt.Sprint(tool["name"]))
	}
	return names
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// The server answers 2026-07-28 requests on both kinds of endpoint with no
// handshake: it names the versions it speaks, lists its tools, and routes a
// query to the instance each request names.
func TestModernProtocolServesWithoutAHandshake(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token, markerDatabase(t, "alpha"), markerDatabase(t, "beta"))

	gateway := &modernClient{handler: handler, path: "/mcp", token: token}
	discovered, _ := gateway.call(t, "server/discover", map[string]any{})["result"].(map[string]any)
	versions := fmt.Sprint(discovered["supportedVersions"])
	for _, want := range []string{modernProtocol, "2025-11-25", "2025-03-26", "2024-11-05"} {
		if !strings.Contains(versions, want) {
			t.Errorf("server/discover supportedVersions = %s, want %s among them", versions, want)
		}
	}

	if names := toolNames(t, gateway); !contains(names, "list_instances") || !contains(names, "query") {
		t.Fatalf("gateway tools = %q, want list_instances and query", names)
	}
	if got := listedInstances(t, gateway); !reflect.DeepEqual(got, []string{"alpha", "beta"}) {
		t.Fatalf("list_instances = %q, want alpha and beta", got)
	}
	for _, instance := range []string{"alpha", "beta"} {
		text, failed := callTool(t, gateway, "query", map[string]any{"instance": instance, "sql": "SELECT value FROM marker"})
		if failed || !strings.Contains(text, instance+"-marker") {
			t.Fatalf("query on %s: failed=%v text=%s", instance, failed, text)
		}
	}

	// A fixed endpoint pins its instance, so the call names none.
	fixed := &modernClient{handler: handler, path: "/db/beta/mcp", token: token}
	if names := toolNames(t, fixed); !contains(names, "query") || contains(names, "list_instances") {
		t.Fatalf("fixed tools = %q, want query and no list_instances", names)
	}
	text, failed := callTool(t, fixed, "query", map[string]any{"sql": "SELECT value FROM marker"})
	if failed || !strings.Contains(text, "beta-marker") {
		t.Fatalf("fixed query: failed=%v text=%s", failed, text)
	}
}

// The token rules do not depend on the protocol: a missing or wrong token is
// 401 before the request is read, and a limited token reaches its instances
// alone, on the gateway, on the fixed endpoints and in the listing.
func TestModernProtocolKeepsTokenRules(t *testing.T) {
	handler := newTestManagedHandler(t, "", markerDatabase(t, "env"))
	createAPIInstance(t, handler, "alpha", sqliteDSN(t, "alpha-marker"))
	createAPIInstance(t, handler, "beta", sqliteDSN(t, "beta-marker"))
	limited := createAPITokenFrom(t, handler, map[string]any{"name": "alpha and env", "instances": []string{"alpha", "env"}})
	wide := createAPIToken(t, handler, "everything", false)

	for _, path := range []string{"/mcp", "/db/alpha/mcp", "/t/" + randomToken(t) + "/mcp"} {
		anonymous := &modernClient{handler: handler, path: path}
		resp := anonymous.post(t, "tools/list", map[string]any{}, nil)
		if resp.Code != http.StatusUnauthorized || !strings.HasPrefix(resp.Header().Get("WWW-Authenticate"), "Bearer ") {
			t.Fatalf("POST %s without a valid token: status=%d challenge=%q, want 401 and a Bearer challenge", path, resp.Code, resp.Header().Get("WWW-Authenticate"))
		}
	}

	prefix := "/t/" + url.PathEscape(limited.Token)
	gateway := &modernClient{handler: handler, path: prefix + "/mcp"}
	if got := listedInstances(t, gateway); !reflect.DeepEqual(got, []string{"alpha", "env"}) {
		t.Fatalf("list_instances for the limited token = %q, want alpha and env", got)
	}
	if text, failed := callTool(t, gateway, "query", map[string]any{"instance": "alpha", "sql": "SELECT value FROM marker"}); failed || !strings.Contains(text, "alpha-marker") {
		t.Fatalf("query on alpha: failed=%v text=%s", failed, text)
	}
	for _, instance := range []string{"beta", "ghost"} {
		text, failed := callTool(t, gateway, "query", map[string]any{"instance": instance, "sql": "SELECT value FROM marker"})
		if !failed || !strings.Contains(text, fmt.Sprintf("may not use instance %q", instance)) || strings.Contains(text, "marker") {
			t.Fatalf("query on %s: failed=%v text=%s; want the scope's refusal", instance, failed, text)
		}
	}

	// A fixed endpoint outside the scope answers like a missing instance.
	alpha := &modernClient{handler: handler, path: prefix + "/db/alpha/mcp"}
	if text, failed := callTool(t, alpha, "query", map[string]any{"sql": "SELECT value FROM marker"}); failed || !strings.Contains(text, "alpha-marker") {
		t.Fatalf("fixed query on alpha: failed=%v text=%s", failed, text)
	}
	missing := (&modernClient{handler: handler, path: prefix + "/db/ghost/mcp"}).post(t, "tools/list", map[string]any{}, nil)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing instance: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}
	beta := (&modernClient{handler: handler, path: prefix + "/db/beta/mcp"}).post(t, "tools/list", map[string]any{}, nil)
	if beta.Code != missing.Code || beta.Body.String() != missing.Body.String() {
		t.Fatalf("instance out of scope: status=%d body=%q, want the answer for a missing instance (%d %q)",
			beta.Code, beta.Body.String(), missing.Code, missing.Body.String())
	}

	everything := &modernClient{handler: handler, path: "/mcp", token: wide.Token}
	if got := listedInstances(t, everything); !reflect.DeepEqual(got, []string{"alpha", "beta", "env"}) {
		t.Fatalf("list_instances for the wide token = %q, want all three", got)
	}
}

// A request whose Mcp-Method or Mcp-Name header disagrees with its body is
// refused with 400 and -32020 before any tool runs.
func TestModernProtocolRefusesMismatchedHeaders(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token, markerDatabase(t, "alpha"))
	gateway := &modernClient{handler: handler, path: "/mcp", token: token}
	list := map[string]any{}
	query := map[string]any{"name": "query", "arguments": map[string]any{"instance": "alpha", "sql": "SELECT value FROM marker"}}

	for _, tc := range []struct {
		name     string
		method   string
		params   map[string]any
		override map[string]string
	}{
		{"the method header names another method", "tools/list", list, map[string]string{"Mcp-Method": "tools/call"}},
		{"the tool header names another tool", "tools/call", query, map[string]string{"Mcp-Name": "list_instances"}},
		{"the tool header is missing", "tools/call", query, map[string]string{"Mcp-Name": ""}},
		{"the method header is missing", "tools/list", list, map[string]string{"Mcp-Method": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := gateway.post(t, tc.method, tc.params, tc.override)
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", resp.Code, resp.Body.String())
			}
			if code := rpcErrorCode(decodeRPC(t, resp)); code != headerMismatch {
				t.Fatalf("error code=%v body=%s, want %d", code, resp.Body.String(), headerMismatch)
			}
			if strings.Contains(resp.Body.String(), "alpha-marker") {
				t.Fatalf("the refused request ran: %s", resp.Body.String())
			}
		})
	}
}

// The handshake versions stay served at the same addresses: a client that
// initializes with any of them is answered in that version, and then lists and
// queries as it always did.
func TestHandshakeVersionsStayServed(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token, markerDatabase(t, "app"))

	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			fixed := &mcpClient{handler: handler, path: "/db/app/mcp", token: token, version: version}
			response := fixed.call(t, "initialize", map[string]any{
				"protocolVersion": version,
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "cmd-test", "version": "1"},
			})
			result, _ := response["result"].(map[string]any)
			if result["protocolVersion"] != version {
				t.Fatalf("initialize with %s was answered in %v", version, result["protocolVersion"])
			}
			if fixed.sessionID == "" {
				t.Fatal("the handshake issued no session")
			}
			if names := toolNames(t, fixed); !contains(names, "query") {
				t.Fatalf("tools = %q, want query", names)
			}
			assertMarker(t, fixed, "app-marker")

			gateway := &mcpClient{handler: handler, path: "/mcp", token: token, version: version}
			gateway.initialize(t)
			if got := listedInstances(t, gateway); !reflect.DeepEqual(got, []string{"app"}) {
				t.Fatalf("list_instances = %q, want app", got)
			}
		})
	}
}
