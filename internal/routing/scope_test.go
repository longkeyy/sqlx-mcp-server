package routing

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// onlyInstances is a scope that reaches the named instances. reads counts how
// often it is read.
func onlyInstances(reads *atomic.Int32, ids ...string) func(context.Context) (func(string) bool, error) {
	return func(context.Context) (func(string) bool, error) {
		if reads != nil {
			reads.Add(1)
		}
		return func(id string) bool { return slices.Contains(ids, id) }, nil
	}
}

func failingScope(context.Context) (func(string) bool, error) {
	return nil, errors.New("token store down")
}

func TestAuthorizerSeesTheTargetInstance(t *testing.T) {
	registry := newMemRegistry()
	registry.put("alpha", markerFixture(t, "alpha"))
	registry.put("beta", markerFixture(t, "beta"))
	var mu sync.Mutex
	var seen []string
	h := newHarness(t, registry, WithAuthorizer(func(_ context.Context, instance, tool string) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, instance+"/"+tool)
		if instance == "beta" || instance == "ghost" {
			return errors.New("outside the token's instances")
		}
		return nil
	}))

	unified := h.client(t, "/mcp", nil)
	unified.mustCall(t, toolListInstances, map[string]any{})
	if got := markerValue(t, unified, map[string]any{"instance": "alpha"}); got != "alpha" {
		t.Fatalf("alpha marker = %q", got)
	}
	// The check comes before the registry is asked, so an instance that does
	// not exist gets the same answer as one outside the scope.
	for _, instance := range []string{"beta", "ghost"} {
		text := toolErrorText(unified.mustFail(t, toolQuery, map[string]any{"instance": instance, "sql": "SELECT 1"}))
		if !strings.Contains(text, "outside the token's instances") || strings.Contains(text, "unknown instance") {
			t.Errorf("%s: error = %q, want the authorizer's answer only", instance, text)
		}
	}
	fixed := h.client(t, "/db/beta/mcp", nil)
	fixed.mustFail(t, toolQuery, map[string]any{"sql": "SELECT 1"})

	mu.Lock()
	defer mu.Unlock()
	want := []string{"/list_instances", "alpha/query", "beta/query", "ghost/query", "beta/query"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("authorizer saw %q, want %q", seen, want)
	}
}

func TestScopeFiltersListInstances(t *testing.T) {
	registry := newMemRegistry()
	for _, id := range []string{"alpha", "beta", "gamma"} {
		registry.put(id, markerFixture(t, id))
	}
	var reads atomic.Int32
	h := newHarness(t, registry, WithScope(onlyInstances(&reads, "alpha", "gamma", "ghost")))

	payload := h.client(t, "/mcp", nil).mustCall(t, toolListInstances, map[string]any{})
	listed, _ := payload["instances"].([]any)
	var ids []string
	for _, item := range listed {
		descriptor, _ := item.(map[string]any)
		ids = append(ids, descriptor["id"].(string))
	}
	if !reflect.DeepEqual(ids, []string{"alpha", "gamma"}) {
		t.Fatalf("listed %q, want alpha and gamma", ids)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("one listing read the scope %d times, want once", got)
	}
}

func TestScopeFailureFailsTheWholeListing(t *testing.T) {
	registry := newMemRegistry()
	registry.put("alpha", markerFixture(t, "alpha"))
	h := newHarness(t, registry, WithScope(failingScope))

	// Like the fixed endpoints, the listing says that the scope could not be
	// read and keeps the storage failure to itself.
	text := toolErrorText(h.client(t, "/mcp", nil).mustFail(t, toolListInstances, map[string]any{}))
	if !strings.Contains(text, "failed to list instances") || strings.Contains(text, "token store down") || strings.Contains(text, "alpha") {
		t.Fatalf("listing error = %q, want a fixed message, no storage details and no instance", text)
	}
}

// probe sends one request and returns its status and body. The timeout ends
// a stream that should not have opened.
func probe(t *testing.T, method, url string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"scope","version":"1"}}}`)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func TestFixedEndpointOutsideTheScopeIsNotFound(t *testing.T) {
	registry := newMemRegistry()
	registry.put("alpha", markerFixture(t, "alpha"))
	registry.put("beta", markerFixture(t, "beta"))
	h := newHarness(t, registry, WithScope(onlyInstances(nil, "alpha")))

	h.client(t, "/db/alpha/mcp", nil)
	unknownStatus, unknownBody := probe(t, http.MethodPost, h.base+"/db/ghost/mcp")
	if unknownStatus != http.StatusNotFound {
		t.Fatalf("unknown instance status = %d, want 404", unknownStatus)
	}
	// tools/list is not a tool call, and fixed tool descriptions carry the
	// instance's database, dialect and memo: the whole endpoint stays shut.
	for _, request := range []struct{ method, path string }{
		{http.MethodPost, "/db/beta/mcp"},
		{http.MethodGet, "/db/beta/mcp"},
		{http.MethodDelete, "/db/beta/mcp"},
		{http.MethodGet, "/db/beta/sse"},
		{http.MethodPost, "/db/beta/message?sessionId=x"},
		{http.MethodPost, "/db/%62eta/mcp"},
	} {
		status, body := probe(t, request.method, h.base+request.path)
		if status != unknownStatus || body != unknownBody {
			t.Errorf("%s %s = %d %q, want the answer for an unknown instance", request.method, request.path, status, body)
		}
	}
}

func TestFixedEndpointScopeFailureIsUnavailable(t *testing.T) {
	registry := newMemRegistry()
	registry.put("alpha", markerFixture(t, "alpha"))
	h := newHarness(t, registry, WithScope(failingScope))

	status, body := probe(t, http.MethodPost, h.base+"/db/alpha/mcp")
	if status != http.StatusServiceUnavailable || strings.Contains(body, "token store down") {
		t.Fatalf("status = %d, body %q; want 503 without the failure's details", status, body)
	}
	// The gateway takes no instance from the path; its tools check each call.
	h.client(t, "/mcp", nil)
}
