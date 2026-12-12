package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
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
	// adminToken opens the management API. It is empty for a handler that was
	// started with no ADMIN_TOKEN, where the first visitor chooses a password.
	adminToken string
	// dataDir holds the stores and the password file.
	dataDir string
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
	return newTestHandlerWith(t, randomToken(t), legacyToken, nil, databases)
}

// newTestSetupHandler builds the handler of a server that was started with
// nothing configured: no ADMIN_TOKEN, and no password until the first visitor
// chooses one.
func newTestSetupHandler(t *testing.T, opts ...adminauth.Option) testHandler {
	t.Helper()
	return newTestHandlerWith(t, "", "", opts, nil)
}

func newTestHandlerWith(t *testing.T, adminToken, legacyToken string, opts []adminauth.Option, databases []config.DatabaseConfig) testHandler {
	t.Helper()
	dataDir := t.TempDir()
	manager, auth, err := openStores(dataDir, legacyToken, databases)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	t.Cleanup(func() { auth.Close() })
	router, err := newManagedRouter(manager, auth)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { router.Close() })
	// What the guard logs is the business of the tests that look for it, which
	// pass their own logger.
	quiet := adminauth.WithLogger(log.New(io.Discard, "", 0))
	guard, err := adminauth.Load(adminToken, dataDir, append([]adminauth.Option{quiet}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	handler, endStreams := newManagedHandler(manager, auth, router, guard)
	return testHandler{Handler: handler, endStreams: endStreams, adminToken: adminToken, dataDir: dataDir}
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

	for _, path := range []string{"/mcp", "/sse", "/message", "/db/app/mcp", "/db/app/sse", "/db/app/message"} {
		// A valid token in the header does not stand in for a wrong one in
		// the path.
		resp := doRequest(t, handler, http.MethodPost, "/t/"+randomToken(t)+path, initializeBody(t), mcpHeaders(token))
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("/t/<wrong token>%s status=%d, want 401", path, resp.Code)
		}
		if challenge := resp.Header().Get("WWW-Authenticate"); !strings.HasPrefix(challenge, "Bearer ") {
			t.Fatalf("/t/<wrong token>%s challenge = %q", path, challenge)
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

func TestManagedMetadataErrorsDoNotExposeDriverText(t *testing.T) {
	h := newTestManagedHandler(t, "", markerDatabase(t, "app"))
	for _, tc := range []struct{ query, want string }{
		{"object_type=table&object_name=missing", "table not found or columns are not visible"},
		{"object_type=secret-type&object_name=secret-object", "could not read object metadata"},
	} {
		r := doRequest(t, h, http.MethodGet, "/api/instances/app/objects/describe?"+tc.query, nil, h.adminHeaders())
		if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), tc.want) || strings.Contains(r.Body.String(), "secret-") {
			t.Errorf("unsafe or unhelpful metadata error: %d %s", r.Code, r.Body.String())
		}
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Error("metadata errors must not be cached")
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
	prefix := regexp.QuoteMeta("/t/" + url.PathEscape(token))
	for _, tc := range []struct {
		name, path, bearer, want string
	}{
		{"unified with header", "/sse", token, `^/message\?sessionId=[0-9a-f-]+$`},
		{"unified with query", "/sse?" + query, "", `^/message\?sessionId=[0-9a-f-]+&` + regexp.QuoteMeta(query) + `$`},
		{"fixed with header", "/db/app/sse", token, `^/db/app/message\?sessionId=[0-9a-f-]+$`},
		{"fixed with query", "/db/app/sse?" + query, "", `^/db/app/message\?sessionId=[0-9a-f-]+&` + regexp.QuoteMeta(query) + `$`},
		{"unified in the path", "/t/" + url.PathEscape(token) + "/sse", "", `^` + prefix + `/message\?sessionId=[0-9a-f-]+$`},
		{"fixed in the path", "/t/" + url.PathEscape(token) + "/db/app/sse", "", `^` + prefix + `/db/app/message\?sessionId=[0-9a-f-]+$`},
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
// the unknown-endpoint fallback, the sign-in routes that need a session, and
// the paths around the three that do not.
var apiRoutes = []string{
	"/api/", "/api/nope",
	"/api/admin/logout", "/api/admin/password", "/api/admin/", "/api/admin/nope",
	"/api/admin/status/", "/api/admin/setup/", "/api/admin/login/",
	"/api/tokens", "/api/tokens/1",
	"/api/connection/test", "/api/connection/test/",
	"/api/settings", "/api/settings/default",
	"/api/instances", "/api/instances/app",
	"/api/instances/app/objects", "/api/instances/app/objects/describe",
}

// TestManagedHandlerRequiresTheAdminTokenOnTheAPI sends every method to every
// /api route. Only "Authorization: Bearer <admin token>" gets through: no
// credentials, a wrong token, an MCP token, and the admin token itself in the
// query, in a cookie, as basic credentials, without the Bearer scheme or in
// another header all get 401, and a refused request changes nothing. The
// cookie and basic credentials are what a browser attaches by itself; if one
// of them could carry the token, a page on another site could use it.
func TestManagedHandlerRequiresTheAdminTokenOnTheAPI(t *testing.T) {
	mcpToken := randomToken(t)
	handler := newTestManagedHandler(t, mcpToken, markerDatabase(t, "app"), markerDatabase(t, "other"))
	bearer := func(token string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + token}
	}
	basic := func(user, password string) map[string]string {
		return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))}
	}
	// carriers puts value under each name, joined by sep (a Cookie header or a query).
	carriers := func(sep, value string, names ...string) string {
		pairs := make([]string, len(names))
		for i, name := range names {
			pairs[i] = name + "=" + value
		}
		return strings.Join(pairs, sep)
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
		{name: "admin token as the password of well-formed basic credentials", headers: basic("admin", handler.adminToken)},
		{name: "admin token as the user name of well-formed basic credentials", headers: basic(handler.adminToken, "")},
		{name: "admin token in cookies", headers: map[string]string{"Cookie": carriers("; ", handler.adminToken,
			"admin-token", "admin_token", "adminToken", "ADMIN_TOKEN", "token", "access_token", "session", "sql-mcp-admin")}},
		{name: "admin token in the query under other names", query: "?" + carriers("&", url.QueryEscape(handler.adminToken),
			"admin_token", "access_token", "api_key", "key", "auth")},
		{name: "admin token in other headers", headers: map[string]string{
			"X-Admin-Token": handler.adminToken, "X-Auth-Token": handler.adminToken, "X-Api-Key": handler.adminToken,
			"Proxy-Authorization": "Bearer " + handler.adminToken,
		}},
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
	methods := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions,
	}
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
		inPath := "/t/" + url.PathEscape(handler.adminToken) + path
		if resp := doRequest(t, handler, http.MethodPost, inPath, initializeBody(t), mcpHeaders("")); resp.Code != http.StatusUnauthorized {
			t.Fatalf("%s with the admin token in the path: status=%d, want 401", path, resp.Code)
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

// TestManagedHandlerServesMCPWithTheTokenInThePath drives a token created
// through the management API over /t/<token>/...: Streamable HTTP on the
// unified and fixed endpoints, SSE through the announced message endpoint,
// the token's permissions and revocation. The prefix opens MCP routes only.
func TestManagedHandlerServesMCPWithTheTokenInThePath(t *testing.T) {
	handler := newTestManagedHandler(t, "", markerDatabase(t, "app"))
	reader := createAPIToken(t, handler, "reader", false)
	prefix := "/t/" + reader.Token

	fixed := &mcpClient{handler: handler, path: prefix + "/db/app/mcp"}
	fixed.initialize(t)
	if listed := fmt.Sprint(fixed.call(t, "tools/list", map[string]any{})); !strings.Contains(listed, "list_objects") {
		t.Fatalf("tools/list through the path token: %s", listed)
	}
	assertMarker(t, fixed, "app-marker")

	unified := &mcpClient{handler: handler, path: prefix + "/mcp"}
	unified.initialize(t)
	queried := unified.call(t, "tools/call", map[string]any{
		"name":      "query",
		"arguments": map[string]any{"instance": "app", "sql": "SELECT value FROM marker"},
	})
	if text := fmt.Sprint(queried); !strings.Contains(text, "app-marker") || strings.Contains(text, "isError:true") {
		t.Fatalf("unified query through the path token: %s", text)
	}

	// The token's permissions still apply on every call.
	denied := fixed.call(t, "tools/call", map[string]any{
		"name":      "execute",
		"arguments": map[string]any{"sql": "DELETE FROM marker"},
	})
	if text := fmt.Sprint(denied); !strings.Contains(text, "isError:true") || !strings.Contains(text, "not authorized") {
		t.Fatalf("a read-only path token ran execute: %s", text)
	}
	assertMarker(t, fixed, "app-marker")

	// SSE: the stream announces its message endpoint under the prefix, and
	// messages posted there reach the session.
	srv := httptest.NewServer(handler)
	// Registered before the stream's cleanup, so the stream ends first and
	// Close does not wait for it.
	t.Cleanup(srv.Close)
	stream := openSSE(t, srv.URL+prefix+"/db/app/sse")
	endpoint := stream.next(t)
	if !strings.HasPrefix(endpoint, prefix+"/db/app/message?sessionId=") {
		t.Fatalf("endpoint event = %q, want it under %s", endpoint, prefix)
	}
	postSSE(t, srv.URL+endpoint, http.StatusAccepted, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "cmd-test", "version": "1"},
		},
	})
	if reply := stream.next(t); !strings.Contains(reply, `"result"`) {
		t.Fatalf("initialize over SSE: %s", reply)
	}
	postSSE(t, srv.URL+endpoint, http.StatusAccepted, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	postSSE(t, srv.URL+endpoint, http.StatusAccepted, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "query", "arguments": map[string]any{"sql": "SELECT value FROM marker"}},
	})
	if reply := stream.next(t); !strings.Contains(reply, "app-marker") {
		t.Fatalf("query over SSE: %s", reply)
	}
	wrongEndpoint := "/t/" + randomToken(t) + strings.TrimPrefix(endpoint, prefix)
	postSSE(t, srv.URL+wrongEndpoint, http.StatusUnauthorized, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	// The prefix opens nothing but the MCP routes.
	for _, path := range []string{"/", "/healthz", "/tokens", "/api/tokens", "/api/instances", "/api/instances/app/objects"} {
		if resp := doRequest(t, handler, http.MethodGet, prefix+path, nil, handler.adminHeaders()); resp.Code != http.StatusNotFound {
			t.Fatalf("GET <prefix>%s status=%d, want 404", path, resp.Code)
		}
	}

	// Revoking the token closes the path at once, sessions included.
	if resp := doRequest(t, handler, http.MethodDelete, "/api/tokens/"+reader.ID, nil, handler.adminHeaders()); resp.Code != http.StatusNoContent {
		t.Fatalf("revoke status=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := doRequest(t, handler, http.MethodPost, prefix+"/db/app/mcp", initializeBody(t), mcpHeaders("")); resp.Code != http.StatusUnauthorized {
		t.Fatalf("revoked path token status=%d, want 401", resp.Code)
	}
	headers := mcpHeaders("")
	headers["Mcp-Session-Id"] = fixed.sessionID
	if resp := doRequest(t, handler, http.MethodPost, prefix+"/db/app/mcp", initializeBody(t), headers); resp.Code != http.StatusUnauthorized {
		t.Fatalf("revoked path token in an open session: status=%d, want 401", resp.Code)
	}
}

// A path under /t/ that holds //, . or .. is no MCP route. The mux would
// redirect it to its cleaned form before the token is checked, with an
// encoded token escaped a second time, so it must not get there: such a path
// gets 401 for a wrong token and 404 for a valid one, never a redirect.
func TestManagedHandlerDoesNotRedirectTokenPaths(t *testing.T) {
	legacy := "le/ga cy+%?#;token"
	handler := newTestManagedHandler(t, legacy, markerDatabase(t, "app"))
	segment := url.PathEscape(legacy)

	for _, tc := range []struct {
		target string
		want   int
	}{
		{"/t//mcp", http.StatusNotFound},
		{"/t/./mcp", http.StatusNotFound},
		{"/t/../mcp", http.StatusNotFound},
		{"/t/../api/tokens", http.StatusNotFound},
		{"/t/" + segment + "//mcp", http.StatusNotFound},
		{"/t/" + segment + "/./mcp", http.StatusNotFound},
		{"/t/" + segment + "/db/app/../app/mcp", http.StatusNotFound},
		{"/t/" + segment + "/db/app/mcp/..", http.StatusNotFound},
		{"/t/" + segment + "/../api/tokens", http.StatusNotFound},
		{"/t/wrong//mcp", http.StatusUnauthorized},
		{"/t/wrong/./db/app/mcp", http.StatusUnauthorized},
		{"/t/wrong/../../api/tokens", http.StatusUnauthorized},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			resp := doRequest(t, handler, method, tc.target, initializeBody(t), mcpHeaders(""))
			if resp.Code != tc.want || resp.Header().Get("Location") != "" {
				t.Fatalf("%s %s: status=%d Location=%q, want %d and no redirect",
					method, tc.target, resp.Code, resp.Header().Get("Location"), tc.want)
			}
		}
	}

	resp := doRequest(t, handler, http.MethodPost, "/t/"+segment+"/db/app/mcp", initializeBody(t), mcpHeaders(""))
	if resp.Code != http.StatusOK {
		t.Fatalf("clean path with the encoded token: status=%d body=%s", resp.Code, resp.Body)
	}
}

// apiToken is a token created through the management API.
type apiToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

func createAPIToken(t *testing.T, handler testHandler, name string, allowExecute bool) apiToken {
	t.Helper()
	return createAPITokenFrom(t, handler, map[string]any{"name": name, "allow_execute": allowExecute})
}

// createAPITokenFrom creates a token from the given request body.
func createAPITokenFrom(t *testing.T, handler testHandler, request map[string]any) apiToken {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	resp := doRequest(t, handler, http.MethodPost, "/api/tokens", bytes.NewReader(body), handler.adminHeaders())
	if resp.Code != http.StatusCreated {
		t.Fatalf("create token status=%d body=%s", resp.Code, resp.Body.String())
	}
	var created apiToken
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil || created.ID == "" || created.Token == "" {
		t.Fatalf("create token: unexpected reply %q (%v)", resp.Body.String(), err)
	}
	return created
}

// sseStream hands out the data lines of an open SSE stream.
type sseStream struct {
	data chan string
}

// openSSE opens an SSE stream that stays open until the test ends.
func openSSE(t *testing.T, target string) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", target, resp.StatusCode)
	}
	stream := &sseStream{data: make(chan string, 16)}
	go func() {
		defer close(stream.data)
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data:"); ok {
				stream.data <- strings.TrimSpace(data)
			}
		}
	}()
	return stream
}

// next returns the next data line, failing the test after 10 seconds.
func (s *sseStream) next(t *testing.T) string {
	t.Helper()
	select {
	case data, ok := <-s.data:
		if !ok {
			t.Fatal("the SSE stream ended")
		}
		return data
	case <-time.After(10 * time.Second):
		t.Fatal("no SSE event within 10 seconds")
	}
	return ""
}

// postSSE posts a JSON-RPC message to an SSE message endpoint and checks the
// status.
func postSSE(t *testing.T, target string, want int, message map[string]any) {
	t.Helper()
	body, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(target, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("POST %s status=%d, want %d", target, resp.StatusCode, want)
	}
}
