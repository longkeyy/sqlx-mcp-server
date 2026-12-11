package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// withHeaders returns a copy of base with extra added on top.
func withHeaders(base, extra map[string]string) map[string]string {
	merged := maps.Clone(base)
	maps.Copy(merged, extra)
	return merged
}

// assertNoCORSHeaders fails when the response grants a page on another origin
// anything: without Access-Control-Allow-* headers a browser neither sends a
// cross-site request that carries Authorization nor lets a page read the reply.
func assertNoCORSHeaders(t *testing.T, label string, resp *httptest.ResponseRecorder) {
	t.Helper()
	for name := range resp.Header() {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			t.Errorf("%s: response carries %s", label, name)
		}
	}
}

// The management API has no rule about Origin. What closes it to a page on
// another site is the admin token, which only the Authorization header can
// carry: the page cannot attach it, cannot read the one the UI keeps for its
// own origin, and the browser's preflight for a request that carries it gets no
// permission. A rule on Origin would add nothing, and it would refuse the UI
// behind a TLS-terminating proxy.
//
// All of this rests on the token being read from the Authorization header
// alone. Should the API ever accept it from a cookie, or accept any other
// credential a browser attaches by itself, these tests are no longer enough:
// a defence against cross-site writes (a rule on Origin, or a CSRF token) has
// to come back with it.
func TestManagementAPIIsClosedToOtherSitesByTheAdminToken(t *testing.T) {
	handler := newTestManagedHandler(t, "")
	dsn := sqliteDSN(t, "origin-marker")
	foreign := map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}

	writes := []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/instances", `{"id":"app","dsn":"` + dsn + `"}`},
		{http.MethodPatch, "/api/instances/app", `{"name":"x"}`},
		{http.MethodDelete, "/api/instances/app", ""},
		{http.MethodPut, "/api/settings/default", `{"instance":"app"}`},
		{http.MethodPost, "/api/connection/test", `{"dsn":"` + dsn + `"}`},
		{http.MethodPost, "/api/tokens", `{"name":"x"}`},
		{http.MethodDelete, "/api/tokens/some-id", ""},
	}

	t.Run("a write without the admin token is refused, whatever the Origin", func(t *testing.T) {
		for _, contentType := range []string{"application/json", "text/plain"} {
			for _, write := range writes {
				for name, auth := range map[string]string{"no token": "", "wrong token": "Bearer " + randomToken(t)} {
					headers := withHeaders(foreign, map[string]string{"Content-Type": contentType})
					if auth != "" {
						headers["Authorization"] = auth
					}
					resp := doRequest(t, handler, write.method, write.path, strings.NewReader(write.body), headers)
					if resp.Code != http.StatusUnauthorized {
						t.Errorf("%s %s (%s, %s): status=%d, want 401", write.method, write.path, contentType, name, resp.Code)
					}
					assertNoCORSHeaders(t, write.method+" "+write.path, resp)
				}
			}
		}
	})

	t.Run("the preflight of a cross-site write grants nothing", func(t *testing.T) {
		for _, write := range writes {
			headers := withHeaders(foreign, map[string]string{
				"Access-Control-Request-Method":  write.method,
				"Access-Control-Request-Headers": "authorization,content-type",
			})
			resp := doRequest(t, handler, http.MethodOptions, write.path, nil, headers)
			if resp.Code != http.StatusUnauthorized {
				t.Errorf("OPTIONS %s: status=%d, want 401", write.path, resp.Code)
			}
			assertNoCORSHeaders(t, "OPTIONS "+write.path, resp)
		}
	})

	t.Run("a write with the admin token needs no particular Origin", func(t *testing.T) {
		for i, tc := range []struct {
			name  string
			extra map[string]string
		}{
			{"another site", foreign},
			{"an opaque origin", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}},
			{"an https origin", map[string]string{"Origin": "https://example.com"}},
			{"no browser headers", nil},
			{"the origin it is served from", map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin"}},
		} {
			headers := withHeaders(handler.adminHeaders(), tc.extra)
			id := "app" + string(rune('a'+i))
			// send makes one call and checks that the answer, whatever it is,
			// grants a page on another origin nothing.
			send := func(method, path, body string, want int) []byte {
				t.Helper()
				resp := doRequest(t, handler, method, path, strings.NewReader(body), headers)
				if resp.Code != want {
					t.Errorf("%s: %s %s status=%d, want %d (body=%s)", tc.name, method, path, resp.Code, want, resp.Body.String())
				}
				assertNoCORSHeaders(t, tc.name+": "+method+" "+path, resp)
				return resp.Body.Bytes()
			}

			send(http.MethodPost, "/api/instances", `{"id":"`+id+`","dsn":"`+dsn+`"}`, http.StatusCreated)
			send(http.MethodPatch, "/api/instances/"+id, `{"name":"renamed"}`, http.StatusOK)
			send(http.MethodPost, "/api/connection/test", `{"dsn":"`+dsn+`"}`, http.StatusOK)
			send(http.MethodPut, "/api/settings/default", `{"instance":"`+id+`"}`, http.StatusOK)
			send(http.MethodGet, "/api/instances", "", http.StatusOK)

			var token struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(send(http.MethodPost, "/api/tokens", `{"name":"`+tc.name+`"}`, http.StatusCreated), &token); err != nil || token.ID == "" {
				t.Fatalf("%s: POST /api/tokens returned no id: %v", tc.name, err)
			}
			send(http.MethodGet, "/api/tokens", "", http.StatusOK)
			send(http.MethodDelete, "/api/tokens/"+token.ID, "", http.StatusNoContent)
			send(http.MethodDelete, "/api/instances/"+id, "", http.StatusNoContent)
		}
	})
}
