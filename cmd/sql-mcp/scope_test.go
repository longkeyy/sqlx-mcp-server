package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
)

// createAPIInstance stores an instance through the management API.
func createAPIInstance(t *testing.T, handler testHandler, id, dsn string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"id": id, "dsn": dsn})
	if err != nil {
		t.Fatal(err)
	}
	resp := doRequest(t, handler, http.MethodPost, "/api/instances", bytes.NewReader(body), handler.adminHeaders())
	if resp.Code != http.StatusCreated {
		t.Fatalf("create instance %s: status=%d body=%s", id, resp.Code, resp.Body.String())
	}
}

// deleteAPIInstance deletes a stored instance through the management API.
func deleteAPIInstance(t *testing.T, handler testHandler, id string) {
	t.Helper()
	resp := doRequest(t, handler, http.MethodDelete, "/api/instances/"+id, nil, handler.adminHeaders())
	if resp.Code != http.StatusNoContent {
		t.Fatalf("delete instance %s: status=%d body=%s", id, resp.Code, resp.Body.String())
	}
}

// rpcCaller sends one JSON-RPC request and returns its decoded response; both
// the handshake client and the 2026-07-28 client do.
type rpcCaller interface {
	call(t *testing.T, method string, params any) map[string]any
}

// callTool calls a tool and returns the text of its result and whether the
// call failed.
func callTool(t *testing.T, client rpcCaller, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	response := client.call(t, "tools/call", map[string]any{"name": name, "arguments": arguments})
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("%s: missing result: %v", name, response)
	}
	content, _ := result["content"].([]any)
	var texts []string
	for _, item := range content {
		part, _ := item.(map[string]any)
		texts = append(texts, fmt.Sprint(part["text"]))
	}
	return strings.Join(texts, "\n"), result["isError"] == true
}

// listedInstances returns the instance IDs list_instances shows the client.
func listedInstances(t *testing.T, client rpcCaller) []string {
	t.Helper()
	text, failed := callTool(t, client, "list_instances", map[string]any{})
	if failed {
		t.Fatalf("list_instances failed: %s", text)
	}
	var payload struct {
		Instances []struct {
			ID string `json:"id"`
		} `json:"instances"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("list_instances payload %q: %v", text, err)
	}
	ids := []string{}
	for _, instance := range payload.Instances {
		ids = append(ids, instance.ID)
	}
	return ids
}

// tokenScope returns the scope GET /api/tokens shows for token id.
func tokenScope(t *testing.T, handler testHandler, id string) (bool, []string) {
	t.Helper()
	var listed struct {
		Tokens []struct {
			ID           string   `json:"id"`
			AllInstances bool     `json:"all_instances"`
			Instances    []string `json:"instances"`
		} `json:"tokens"`
	}
	decodeAPIResponse(t, handler, "/api/tokens", &listed)
	for _, token := range listed.Tokens {
		if token.ID == id {
			return token.AllInstances, token.Instances
		}
	}
	t.Fatalf("token %s is not listed", id)
	return false, nil
}

// A token limited to some instances reaches those alone, however it is
// presented: list_instances shows no other, a call on another fails the way a
// call on a missing instance does, and the fixed endpoint of another answers
// like that of a missing instance. Deleting an instance takes it out of the
// token's reach for good: an instance created later under the same ID is out
// of reach too.
func TestManagedHandlerLimitsTokensToTheirInstances(t *testing.T) {
	handler := newTestManagedHandler(t, "", markerDatabase(t, "env"))
	createAPIInstance(t, handler, "alpha", sqliteDSN(t, "alpha-marker"))
	createAPIInstance(t, handler, "beta", sqliteDSN(t, "beta-marker"))

	// Every instance must exist; the instance from the environment does.
	body := `{"name":"ghost","instances":["ghost"]}`
	if resp := doRequest(t, handler, http.MethodPost, "/api/tokens", strings.NewReader(body), handler.adminHeaders()); resp.Code != http.StatusBadRequest || !strings.Contains(resp.Body.String(), `unknown instance \"ghost\"`) {
		t.Fatalf("token for a missing instance: status=%d body=%s; want 400", resp.Code, resp.Body.String())
	}
	scoped := createAPITokenFrom(t, handler, map[string]any{"name": "alpha and env", "instances": []string{" Alpha ", "env", "alpha"}})
	if all, instances := tokenScope(t, handler, scoped.ID); all || !reflect.DeepEqual(instances, []string{"alpha", "env"}) {
		t.Fatalf("listed scope: all=%v instances=%q; want alpha and env", all, instances)
	}

	prefix := "/t/" + url.PathEscape(scoped.Token)
	gateway := &mcpClient{handler: handler, path: prefix + "/mcp"}
	gateway.initialize(t)
	if got := listedInstances(t, gateway); !reflect.DeepEqual(got, []string{"alpha", "env"}) {
		t.Fatalf("list_instances = %q, want alpha and env", got)
	}
	if text, failed := callTool(t, gateway, "query", map[string]any{"instance": "alpha", "sql": "SELECT value FROM marker"}); failed || !strings.Contains(text, "alpha-marker") {
		t.Fatalf("query on alpha: %s", text)
	}
	refused := func(instance string) {
		t.Helper()
		text, failed := callTool(t, gateway, "query", map[string]any{"instance": instance, "sql": "SELECT value FROM marker"})
		if !failed || !strings.Contains(text, fmt.Sprintf("may not use instance %q", instance)) || strings.Contains(text, "marker") {
			t.Fatalf("query on %s: failed=%v text=%s; want the scope's refusal", instance, failed, text)
		}
	}
	refused("beta")
	refused("ghost")

	// Fixed endpoints: one in scope opens; one out of scope answers like a
	// missing instance, whether the token comes in the path, the header or
	// the query.
	fixed := &mcpClient{handler: handler, path: prefix + "/db/alpha/mcp"}
	fixed.initialize(t)
	assertMarker(t, fixed, "alpha-marker")
	missing := doRequest(t, handler, http.MethodPost, prefix+"/db/ghost/mcp", initializeBody(t), mcpHeaders(""))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing instance status=%d body=%s", missing.Code, missing.Body.String())
	}
	outOfScope := func(target, bearer string) {
		t.Helper()
		resp := doRequest(t, handler, http.MethodPost, target, initializeBody(t), mcpHeaders(bearer))
		if resp.Code != missing.Code || resp.Body.String() != missing.Body.String() {
			t.Fatalf("POST %s: status=%d body=%q; want the answer for a missing instance", target, resp.Code, resp.Body.String())
		}
	}
	outOfScope(prefix+"/db/beta/mcp", "")
	outOfScope("/db/beta/mcp", scoped.Token)
	outOfScope("/db/beta/mcp?token="+url.QueryEscape(scoped.Token), "")
	header := &mcpClient{handler: handler, path: "/mcp", token: scoped.Token}
	header.initialize(t)
	if got := listedInstances(t, header); !reflect.DeepEqual(got, []string{"alpha", "env"}) {
		t.Fatalf("list_instances with the header = %q, want alpha and env", got)
	}

	// Deleting alpha takes it out of reach; a new alpha stays out of reach.
	deleteAPIInstance(t, handler, "alpha")
	if all, instances := tokenScope(t, handler, scoped.ID); all || !reflect.DeepEqual(instances, []string{"env"}) {
		t.Fatalf("scope after deleting alpha: all=%v instances=%q; want env", all, instances)
	}
	createAPIInstance(t, handler, "alpha", sqliteDSN(t, "new-alpha-marker"))
	if got := listedInstances(t, gateway); !reflect.DeepEqual(got, []string{"env"}) {
		t.Fatalf("list_instances after alpha came back = %q, want env alone", got)
	}
	refused("alpha")
	outOfScope(prefix+"/db/alpha/mcp", "")
	envClient := &mcpClient{handler: handler, path: prefix + "/db/env/mcp"}
	envClient.initialize(t)
	assertMarker(t, envClient, "env-marker")

	// A token for every instance reaches the new alpha as well.
	everything := createAPIToken(t, handler, "everything", false)
	if all, instances := tokenScope(t, handler, everything.ID); !all || len(instances) != 0 || instances == nil {
		t.Fatalf("scope of a token for every instance: all=%v instances=%q", all, instances)
	}
	wide := &mcpClient{handler: handler, path: "/t/" + url.PathEscape(everything.Token) + "/db/alpha/mcp"}
	wide.initialize(t)
	assertMarker(t, wide, "new-alpha-marker")
}

// Deleting the last instance a token reaches leaves it reaching none, never
// every instance.
func TestManagedHandlerTokenWithoutInstancesReachesNone(t *testing.T) {
	handler := newTestManagedHandler(t, "")
	createAPIInstance(t, handler, "alpha", sqliteDSN(t, "alpha-marker"))
	createAPIInstance(t, handler, "beta", sqliteDSN(t, "beta-marker"))
	scoped := createAPITokenFrom(t, handler, map[string]any{"name": "alpha only", "instances": []string{"alpha"}})
	deleteAPIInstance(t, handler, "alpha")

	if all, instances := tokenScope(t, handler, scoped.ID); all || instances == nil || len(instances) != 0 {
		t.Fatalf("scope after its last instance went: all=%v instances=%q; want none", all, instances)
	}
	gateway := &mcpClient{handler: handler, path: "/t/" + url.PathEscape(scoped.Token) + "/mcp"}
	gateway.initialize(t)
	if got := listedInstances(t, gateway); len(got) != 0 {
		t.Fatalf("list_instances = %q, want none", got)
	}
	resp := doRequest(t, handler, http.MethodPost, "/t/"+url.PathEscape(scoped.Token)+"/db/beta/mcp", initializeBody(t), mcpHeaders(""))
	if resp.Code != http.StatusNotFound {
		t.Fatalf("beta status=%d, want 404", resp.Code)
	}
}

func TestOpenStoresSaysWhichStoreFailed(t *testing.T) {
	if _, _, err := openStores(filepath.Join(t.TempDir(), "a?b"), "", nil); err == nil || !strings.HasPrefix(err.Error(), "management store: ") {
		t.Fatalf("instance store failure: err = %v", err)
	}
	dataDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dataDir, "tokens.sqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openStores(dataDir, "", nil); err == nil || !strings.HasPrefix(err.Error(), "token store: ") {
		t.Fatalf("token store failure: err = %v", err)
	}
}

// When the instances cannot be listed, a token cannot be limited to any: the
// API fails instead of calling the instance unknown.
func TestScopedTokenNeedsTheInstanceList(t *testing.T) {
	manager, auth, err := openStores(t.TempDir(), "", []config.DatabaseConfig{markerDatabase(t, "env")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { auth.Close() })
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	resp := doRequest(t, auth.Handler(), http.MethodPost, "/api/tokens", strings.NewReader(`{"name":"env","instances":["env"]}`), map[string]string{"Content-Type": "application/json"})
	if resp.Code != http.StatusInternalServerError || strings.Contains(resp.Body.String(), "env") {
		t.Fatalf("status=%d body=%s; want 500 without details", resp.Code, resp.Body.String())
	}
}
