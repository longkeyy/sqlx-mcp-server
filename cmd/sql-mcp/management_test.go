package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	"github.com/longkeyy/sqlx-mcp-server/internal/instances"
	"github.com/longkeyy/sqlx-mcp-server/internal/routing"
	"github.com/longkeyy/sqlx-mcp-server/internal/tokens"
)

func TestManagedMetadataAndExternalProtection(t *testing.T) {
	manager, err := instances.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	manager.SetExternal([]config.DatabaseConfig{{ID: "external", Name: "External", DSN: "sqlite://" + filepath.Join(t.TempDir(), "db.sqlite")}})
	router, err := routing.New(manager)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"PATCH", "/api/instances/external", `{"name":"Changed"}`, 403},
		{"DELETE", "/api/instances/external", "", 403},
		{"POST", "/api/instances", `{"id":"external","dsn":"sqlite:///tmp/ignored.db"}`, 409},
		{"PUT", "/api/settings/default", `{"instance":"external"}`, 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		manager.Handler().ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, res.Code, res.Body.String())
		}
	}
	if id, err := manager.Default(context.Background()); err != nil || id != "external" {
		t.Fatalf("default=%q err=%v", id, err)
	}
	for _, tc := range []struct {
		method, query string
		status        int
	}{
		{"GET", "", 200}, {"GET", "?sql=DROP+TABLE+x", 400}, {"GET", "?page_size=2&page_size=3", 400}, {"POST", "", 405},
	} {
		res := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "/api/instances/external/objects"+tc.query, nil)
		serveMetadata(res, req, router, []string{"external", "objects"})
		if res.Code != tc.status {
			t.Fatalf("metadata %s status=%d body=%s", tc.query, res.Code, res.Body.String())
		}
		if tc.status == http.StatusOK {
			var result map[string]any
			if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if _, ok := result["objects"]; !ok {
				t.Fatalf("missing objects: %s", res.Body.String())
			}
		}
	}
}

// testHandler is the handler `serve` mounts, with what tests need to drive it.
type testHandler struct {
	http.Handler
	// endStreams ends the long-lived streams, as shutdown does.
	endStreams func()
	// adminToken opens the management API.
	adminToken string
}

// adminHeaders returns JSON request headers that carry the admin token.
func (h testHandler) adminHeaders() map[string]string {
	return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + h.adminToken}
}

// newTestManagedHandler builds the handler `serve` mounts, over fresh stores in
// a temporary data directory with the given env-style databases and a random
// admin token.
func newTestManagedHandler(t *testing.T, legacyToken string, databases ...config.DatabaseConfig) testHandler {
	t.Helper()
	dataDir := t.TempDir()
	manager, err := instances.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	manager.SetExternal(databases)
	auth, err := tokens.Open(dataDir, legacyToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { auth.Close() })
	router, err := newManagedRouter(manager, auth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { router.Close() })
	adminToken := randomToken(t)
	guard, err := adminauth.Load(adminToken, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	handler, endStreams := newManagedHandler(manager, auth, router, guard)
	return testHandler{Handler: handler, endStreams: endStreams, adminToken: adminToken}
}

// markerDatabase is an env-style database whose marker table holds id+"-marker".
func markerDatabase(t *testing.T, id string) config.DatabaseConfig {
	t.Helper()
	return config.DatabaseConfig{ID: id, Name: id, DSN: sqliteDSN(t, id+"-marker")}
}

func TestManagedHandlerServesHealthzWithoutDatabases(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token)

	// Liveness works without credentials even when auth is enabled.
	resp := doRequest(t, handler, http.MethodGet, "/healthz", nil, nil)
	if resp.Code != http.StatusOK {
		t.Fatalf("/healthz status=%d body=%s", resp.Code, resp.Body.String())
	}
	var health map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &health); err != nil || health["status"] != "ok" {
		t.Fatalf("unexpected health payload %q: %v", resp.Body.String(), err)
	}
	if head := doRequest(t, handler, http.MethodHead, "/healthz", nil, nil); head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("HEAD /healthz status=%d body=%q", head.Code, head.Body.String())
	}
	if resp := doRequest(t, handler, http.MethodPost, "/healthz", nil, nil); resp.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status=%d, want 405", resp.Code)
	}

	// The unified gateway needs a token but no database; unknown instances
	// have no endpoint at all.
	if resp := doRequest(t, handler, http.MethodPost, "/mcp", initializeBody(t), mcpHeaders("")); resp.Code != http.StatusUnauthorized {
		t.Fatalf("/mcp without token status=%d, want 401", resp.Code)
	}
	(&mcpClient{handler: handler, path: "/mcp", token: token}).initialize(t)
	if resp := doRequest(t, handler, http.MethodPost, "/db/missing/mcp", initializeBody(t), mcpHeaders(token)); resp.Code != http.StatusNotFound {
		t.Fatalf("unknown instance status=%d, want 404", resp.Code)
	}
}

func TestManagedHandlerRequiresTokenOnMCPRoutes(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token, markerDatabase(t, "app"))

	for _, path := range []string{"/mcp", "/sse", "/message", "/db/app/mcp", "/db/app/sse", "/db/app/message"} {
		for _, presented := range []string{"", randomToken(t)} {
			resp := doRequest(t, handler, http.MethodPost, path, initializeBody(t), mcpHeaders(presented))
			if resp.Code != http.StatusUnauthorized {
				t.Fatalf("%s (token presented: %t) status=%d, want 401", path, presented != "", resp.Code)
			}
			if challenge := resp.Header().Get("WWW-Authenticate"); !strings.HasPrefix(challenge, "Bearer ") {
				t.Fatalf("%s challenge = %q", path, challenge)
			}
		}
	}

	client := &mcpClient{handler: handler, path: "/db/app/mcp", token: token}
	client.initialize(t)
	assertMarker(t, client, "app-marker")
}

// TestManagedHandlerServesTheManagementAPI drives the /api routes through the
// handler serve mounts: the instance and token APIs, metadata read through the
// router, and the JSON 404 for unknown endpoints.
func TestManagedHandlerServesTheManagementAPI(t *testing.T) {
	handler := newTestManagedHandler(t, "", markerDatabase(t, "app"))

	var list struct {
		Instances []struct {
			ID string `json:"id"`
		} `json:"instances"`
	}
	decodeAPIResponse(t, handler, "/api/instances", &list)
	if len(list.Instances) != 1 || list.Instances[0].ID != "app" {
		t.Fatalf("instances = %+v, want the app database", list.Instances)
	}

	var objects struct {
		Objects []struct {
			Name string `json:"name"`
		} `json:"objects"`
	}
	decodeAPIResponse(t, handler, "/api/instances/app/objects", &objects)
	if len(objects.Objects) != 1 || objects.Objects[0].Name != "marker" {
		t.Fatalf("objects = %+v, want the marker table", objects.Objects)
	}
	var described map[string]any
	decodeAPIResponse(t, handler, "/api/instances/app/objects/describe?object_name=marker", &described)
	if !strings.Contains(fmt.Sprint(described), "value") {
		t.Fatalf("describe did not return the marker columns: %v", described)
	}

	var tokenList map[string]any
	decodeAPIResponse(t, handler, "/api/tokens", &tokenList)

	for _, path := range []string{"/api/", "/api/nope", "/api/instances/app/nope"} {
		resp := doRequest(t, handler, http.MethodGet, path, nil, handler.adminHeaders())
		if resp.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, want 404", path, resp.Code)
		}
		if contentType := resp.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
			t.Fatalf("GET %s content type = %q, want JSON", path, contentType)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || body.Error == "" {
			t.Fatalf("GET %s body is not a JSON error: %q (%v)", path, resp.Body.String(), err)
		}
	}
}

// decodeAPIResponse GETs path with the admin token, requires 200 with a JSON
// body and decodes it.
func decodeAPIResponse(t *testing.T, handler testHandler, path string, target any) {
	t.Helper()
	resp := doRequest(t, handler, http.MethodGet, path, nil, handler.adminHeaders())
	if resp.Code != http.StatusOK {
		t.Fatalf("GET %s status=%d body=%s", path, resp.Code, resp.Body.String())
	}
	if contentType := resp.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("GET %s content type = %q, want JSON", path, contentType)
	}
	if err := json.Unmarshal(resp.Body.Bytes(), target); err != nil {
		t.Fatalf("GET %s: invalid JSON %q: %v", path, resp.Body.String(), err)
	}
}

// TestManagedHandlerSSEEndpointEvents pins the exact message endpoint each
// SSE stream announces, including the token query a client connected with.
func TestManagedHandlerSSEEndpointEvents(t *testing.T) {
	token := randomToken(t)
	handler := newTestManagedHandler(t, token, markerDatabase(t, "app"))
	srv := httptest.NewServer(handler)
	defer srv.Close()

	query := "token=" + url.QueryEscape(token)
	for _, tc := range []struct {
		name, path, bearer, want string
	}{
		{"unified with header", "/sse", token, `^/message\?sessionId=[0-9a-f-]+$`},
		{"unified with query", "/sse?" + query, "", `^/message\?sessionId=[0-9a-f-]+&` + regexp.QuoteMeta(query) + `$`},
		{"fixed with header", "/db/app/sse", token, `^/db/app/message\?sessionId=[0-9a-f-]+$`},
		{"fixed with query", "/db/app/sse?" + query, "", `^/db/app/message\?sessionId=[0-9a-f-]+&` + regexp.QuoteMeta(query) + `$`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if event := sseEndpoint(t, srv.URL+tc.path, tc.bearer); !regexp.MustCompile(tc.want).MatchString(event) {
				t.Fatalf("endpoint event = %q, want match for %s", event, tc.want)
			}
		})
	}
}

// sseEndpoint opens an SSE stream and returns the message endpoint it
// announces. A non-empty bearer is sent in the Authorization header.
func sseEndpoint(t *testing.T, target, bearer string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", target, resp.StatusCode)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("GET %s content type = %q", target, contentType)
	}
	return readEndpointEvent(t, resp.Body)
}

// apiRoutes holds a path under every /api route the handler mounts, including
// the unknown-endpoint fallback.
var apiRoutes = []string{
	"/api/", "/api/nope",
	"/api/tokens", "/api/tokens/1",
	"/api/connection/test", "/api/connection/test/",
	"/api/settings", "/api/settings/default",
	"/api/instances", "/api/instances/app",
	"/api/instances/app/objects", "/api/instances/app/objects/describe",
}

// TestManagedHandlerRequiresTheAdminTokenOnTheAPI sends every method to every
// /api route. Only "Authorization: Bearer <admin token>" gets through: no
// credentials, a wrong token, an MCP token, a token in the query and a header
// without the Bearer scheme all get 401, and a refused request changes nothing.
func TestManagedHandlerRequiresTheAdminTokenOnTheAPI(t *testing.T) {
	mcpToken := randomToken(t)
	handler := newTestManagedHandler(t, mcpToken, markerDatabase(t, "app"), markerDatabase(t, "other"))
	bearer := func(token string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token}
	}
	refusals := []struct {
		name    string
		query   string
		headers map[string]string
		invalid bool
	}{
		{name: "no credentials"},
		{name: "wrong token", headers: bearer(randomToken(t)), invalid: true},
		{name: "MCP token", headers: bearer(mcpToken), invalid: true},
		{name: "admin token in the query", query: "?token=" + url.QueryEscape(handler.adminToken)},
		{name: "MCP token in the query", query: "?token=" + url.QueryEscape(mcpToken)},
		{name: "admin token without the scheme", headers: map[string]string{"Authorization": handler.adminToken}},
		{name: "admin token as basic credentials", headers: map[string]string{"Authorization": "Basic " + handler.adminToken}},
	}
	// Reaching the API, this body would create a token and an instance and
	// make "other" the default instance.
	body, err := json.Marshal(map[string]any{
		"name": "intruder", "allow_execute": true,
		"id": "intruder", "dsn": sqliteDSN(t, "intruder"),
		"instance": "other",
	})
	if err != nil {
		t.Fatal(err)
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	state := func() string {
		var out strings.Builder
		for _, path := range []string{"/api/tokens", "/api/instances", "/api/settings"} {
			resp := doRequest(t, handler, http.MethodGet, path, nil, handler.adminHeaders())
			if resp.Code != http.StatusOK {
				t.Fatalf("GET %s with the admin token: status=%d body=%s", path, resp.Code, resp.Body.String())
			}
			out.WriteString(resp.Body.String())
		}
		return out.String()
	}
	before := state()
	if strings.Contains(before, `"default_instance":"other"`) {
		t.Fatalf("test setup: other is already the default: %s", before)
	}

	for _, path := range apiRoutes {
		for _, method := range methods {
			for _, refusal := range refusals {
				resp := doRequest(t, handler, method, path+refusal.query, bytes.NewReader(body), refusal.headers)
				if resp.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s with %s: status=%d, want 401 (body=%s)", method, path, refusal.name, resp.Code, resp.Body.String())
				}
				challenge := resp.Header().Get("WWW-Authenticate")
				if !strings.HasPrefix(challenge, `Bearer realm="sql-mcp-admin"`) || strings.Contains(challenge, "invalid_token") != refusal.invalid {
					t.Fatalf("%s %s with %s: challenge = %q", method, path, refusal.name, challenge)
				}
				var errorBody struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(resp.Body.Bytes(), &errorBody); err != nil || errorBody.Error == "" {
					t.Fatalf("%s %s with %s: body is not a JSON error: %q", method, path, refusal.name, resp.Body.String())
				}
			}
		}
	}
	if after := state(); after != before {
		t.Fatalf("refused requests changed the management state:\nbefore %s\nafter  %s", before, after)
	}

	// With the admin token every route answers; what it answers is the API's
	// business, and the API tests cover it.
	for _, path := range apiRoutes {
		for _, method := range methods {
			resp := doRequest(t, handler, method, path, bytes.NewReader(body), handler.adminHeaders())
			if resp.Code == http.StatusUnauthorized {
				t.Fatalf("%s %s with the admin token: status=401 (body=%s)", method, path, resp.Body.String())
			}
		}
	}
	if after := state(); !strings.Contains(after, `"default_instance":"other"`) || !strings.Contains(after, "intruder") {
		t.Fatalf("requests with the admin token did not reach the API: %s", after)
	}
}

// TestManagedHandlerKeepsTheAdminTokenOffMCP checks that the admin token is not
// an MCP credential, and that the UI and the liveness probe need no token.
func TestManagedHandlerKeepsTheAdminTokenOffMCP(t *testing.T) {
	handler := newTestManagedHandler(t, randomToken(t), markerDatabase(t, "app"))

	for _, path := range []string{"/mcp", "/sse", "/message", "/db/app/mcp", "/db/app/sse", "/db/app/message"} {
		if resp := doRequest(t, handler, http.MethodPost, path, initializeBody(t), mcpHeaders(handler.adminToken)); resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s with the admin token as bearer: status=%d, want 401", path, resp.Code)
		}
		query := path + "?token=" + url.QueryEscape(handler.adminToken)
		if resp := doRequest(t, handler, http.MethodPost, query, initializeBody(t), mcpHeaders("")); resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s with the admin token in the query: status=%d, want 401", path, resp.Code)
		}
	}

	for _, path := range []string{"/", "/healthz"} {
		resp := doRequest(t, handler, http.MethodGet, path, nil, nil)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s without a token: status=%d, want 200", path, resp.Code)
		}
	}
	if resp := doRequest(t, handler, http.MethodGet, "/", nil, nil); !strings.Contains(resp.Body.String(), "<html") {
		t.Fatalf("GET / did not serve the UI: %.200q", resp.Body.String())
	}
}
