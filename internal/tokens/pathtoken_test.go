package tokens

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

// pathRequest records what the handler behind PathMiddleware received.
type pathRequest struct {
	calls                int
	path, escaped, query string
	token, prefix        string
}

func pathDownstream(seen *pathRequest) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.calls++
		seen.path = r.URL.Path
		seen.escaped = r.URL.EscapedPath()
		seen.query = r.URL.RawQuery
		seen.token = TokenFromContext(r.Context())
		seen.prefix = PathPrefix(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestPathMiddlewareServesTheRestOfThePath(t *testing.T) {
	manager, _ := openTestManager(t, "")
	_, secret := mustCreateToken(t, manager, "reader", false)
	seen := &pathRequest{}
	handler := manager.PathMiddleware(pathDownstream(seen))

	for _, tc := range []struct {
		name, rest, path, escaped, query string
	}{
		{"unified", "/mcp", "/mcp", "/mcp", ""},
		{"fixed with a query", "/db/app/sse?x=1&token=other", "/db/app/sse", "/db/app/sse", "x=1&token=other"},
		{"escaped instance", "/db/a%2Fb/mcp", "/db/a/b/mcp", "/db/a%2Fb/mcp", ""},
		{"nothing after the slash", "/", "/", "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*seen = pathRequest{}
			rec := serveThrough(handler, http.MethodPost, "/t/"+secret+tc.rest, nil)
			if rec.Code != http.StatusNoContent || seen.calls != 1 {
				t.Fatalf("status = %d after %d calls, want 204 after one: %s", rec.Code, seen.calls, rec.Body)
			}
			if seen.path != tc.path || seen.escaped != tc.escaped || seen.query != tc.query {
				t.Fatalf("next saw path %q (escaped %q) and query %q, want %q (%q) and %q",
					seen.path, seen.escaped, seen.query, tc.path, tc.escaped, tc.query)
			}
			if seen.token != secret {
				t.Fatalf("TokenFromContext = %q, want the token from the path", seen.token)
			}
			if want := "/t/" + secret; seen.prefix != want {
				t.Fatalf("PathPrefix = %q, want %q", seen.prefix, want)
			}
		})
	}
}

// A legacy AUTH_TOKEN may hold any character. In the path it is
// percent-encoded, and the prefix keeps the encoding the client used.
func TestPathMiddlewareDecodesAnEscapedToken(t *testing.T) {
	legacy := "le/ga cy+%?#;token"
	manager, _ := openTestManager(t, legacy)
	seen := &pathRequest{}
	handler := manager.PathMiddleware(pathDownstream(seen))

	// Go's PathEscape leaves "+" alone; JavaScript's encodeURIComponent
	// encodes it too.
	for _, segment := range []string{url.PathEscape(legacy), "le%2Fga%20cy%2B%25%3F%23%3Btoken"} {
		*seen = pathRequest{}
		rec := serveThrough(handler, http.MethodGet, "/t/"+segment+"/db/app/sse", nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: status = %d, want 204: %s", segment, rec.Code, rec.Body)
		}
		if seen.token != legacy {
			t.Fatalf("%s: TokenFromContext = %q, want %q", segment, seen.token, legacy)
		}
		if want := "/t/" + segment; seen.prefix != want {
			t.Fatalf("PathPrefix = %q, want %q", seen.prefix, want)
		}
		if seen.path != "/db/app/sse" || seen.escaped != "/db/app/sse" {
			t.Fatalf("%s: next saw %q (escaped %q), want /db/app/sse", segment, seen.path, seen.escaped)
		}
	}
}

// Only the token in the path counts: a valid token in the header or the query
// does not stand in for a wrong one in the path.
func TestPathMiddlewareRefusesAWrongToken(t *testing.T) {
	manager, _ := openTestManager(t, "")
	_, secret := mustCreateToken(t, manager, "reader", false)
	seen := &pathRequest{}
	handler := manager.PathMiddleware(pathDownstream(seen))

	for _, tc := range []struct {
		name, target string
		headers      map[string]string
	}{
		{"unknown token", "/t/nope/mcp", nil},
		{"longer token", "/t/" + secret + "x/mcp", nil},
		{"valid bearer", "/t/nope/mcp", map[string]string{"Authorization": "Bearer " + secret}},
		{"valid query", "/t/nope/mcp?token=" + secret, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveThrough(handler, http.MethodPost, tc.target, tc.headers)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			if got, want := rec.Header().Get("WWW-Authenticate"), `Bearer realm="sql-mcp", error="invalid_token"`; got != want {
				t.Fatalf("WWW-Authenticate = %q, want %q", got, want)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if seen.calls != 0 {
				t.Fatalf("next called %d times for a refused token", seen.calls)
			}
		})
	}
}

// A path that holds no token, or nothing after it, is not a route. Dot
// segments are refused because a client resolving an announced message
// endpoint would read them as "this" and "parent" directory.
func TestPathMiddlewareAnswers404ForMalformedPaths(t *testing.T) {
	manager, _ := openTestManager(t, "")
	_, secret := mustCreateToken(t, manager, "reader", false)
	seen := &pathRequest{}
	handler := manager.PathMiddleware(pathDownstream(seen))

	for _, target := range []string{
		"/t/",
		"/t/" + secret,
		"/t//mcp",
		"/t/%20/mcp",
		"/t/./mcp",
		"/t/../mcp",
		"/t/%2e/mcp",
		"/t/%2E%2E/mcp",
		"/%74/" + secret + "/mcp",
		"/mcp",
	} {
		rec := serveThrough(handler, http.MethodGet, target, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404", target, rec.Code)
		}
		if seen.calls != 0 {
			t.Fatalf("%s: next called for a malformed path", target)
		}
	}
}

// The token store decides as it does for Middleware: anyone gets through
// during bootstrap, a revoked token is refused at once, and a closed store
// fails closed.
func TestPathMiddlewareFollowsTheTokenStore(t *testing.T) {
	manager, _ := openTestManager(t, "")
	seen := &pathRequest{}
	handler := manager.PathMiddleware(pathDownstream(seen))

	if rec := serveThrough(handler, http.MethodGet, "/t/anything/mcp", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("bootstrap status = %d, want 204", rec.Code)
	}
	rec, secret := mustCreateToken(t, manager, "reader", false)
	if got := serveThrough(handler, http.MethodGet, "/t/anything/mcp", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("status after the first token = %d, want 401", got.Code)
	}
	if got := serveThrough(handler, http.MethodGet, "/t/"+secret+"/mcp", nil); got.Code != http.StatusNoContent {
		t.Fatalf("valid token status = %d, want 204", got.Code)
	}
	if removed, err := manager.revokeToken(context.Background(), rec.ID); err != nil || !removed {
		t.Fatalf("revoke: removed=%v err=%v", removed, err)
	}
	if got := serveThrough(handler, http.MethodGet, "/t/"+secret+"/mcp", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", got.Code)
	}

	_, other := mustCreateToken(t, manager, "other", false)
	if err := manager.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := serveThrough(handler, http.MethodGet, "/t/"+other+"/mcp", nil); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed store status = %d, want 503", got.Code)
	}
}

func TestPathPrefixIsEmptyWithoutAPathToken(t *testing.T) {
	if got := PathPrefix(context.Background()); got != "" {
		t.Fatalf("PathPrefix(empty context) = %q, want empty", got)
	}
	manager, _ := openTestManager(t, "")
	_, secret := mustCreateToken(t, manager, "reader", false)
	seen := &pathRequest{}
	rec := serveThrough(manager.Middleware(pathDownstream(seen)), http.MethodGet, "/mcp?token="+secret, nil)
	if rec.Code != http.StatusNoContent || seen.token != secret {
		t.Fatalf("query token: status = %d, token %q", rec.Code, seen.token)
	}
	if seen.prefix != "" {
		t.Fatalf("PathPrefix after Middleware = %q, want empty", seen.prefix)
	}
}

func TestPathMiddlewareRequiresHandler(t *testing.T) {
	manager, _ := openTestManager(t, "")
	defer func() {
		if recover() == nil {
			t.Fatal("expected PathMiddleware(nil) to panic")
		}
	}()
	manager.PathMiddleware(nil)
}
