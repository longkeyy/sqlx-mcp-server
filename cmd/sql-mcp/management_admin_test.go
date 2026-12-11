package main

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
)

// adminRequest sends one request to handler as a browser on another machine
// would: to 127.0.0.1, from 192.0.2.1, with a JSON body when there is one.
// options adjust the request before it is sent.
func adminRequest(t *testing.T, handler http.Handler, method, path, body string, options ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:8088"+path, strings.NewReader(body))
	req.RemoteAddr = "192.0.2.1:4000"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, option := range options {
		option(req)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func withHost(host string) func(*http.Request) { return func(r *http.Request) { r.Host = host } }
func withHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}
func withoutHeader(name string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Del(name) }
}

func passwordBody(password string) string { return `{"password":"` + password + `"}` }

// The three routes that sign in answer without credentials, each at its exact
// path. Everything else under /api/admin/ is guarded like the rest of /api.
func TestOnlyThreeAdminRoutesAnswerWithoutCredentials(t *testing.T) {
	handler := newTestSetupHandler(t)

	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/admin/status", "", http.StatusOK},
		// There is no password yet, so a login is answered, not refused by the guard.
		{http.MethodPost, "/api/admin/login", passwordBody("some password"), http.StatusConflict},
		{http.MethodPost, "/api/admin/setup", passwordBody("short"), http.StatusBadRequest},
	} {
		resp := adminRequest(t, handler, tc.method, tc.path, tc.body)
		if resp.Code != tc.want {
			t.Errorf("%s %s status=%d, want %d (body=%s)", tc.method, tc.path, resp.Code, tc.want, resp.Body.String())
		}
		if challenge := resp.Header().Get("WWW-Authenticate"); challenge != "" {
			t.Errorf("%s %s carries the challenge %q: it is no guarded route", tc.method, tc.path, challenge)
		}
	}

	for _, path := range []string{
		"/api/admin/logout", "/api/admin/password", "/api/admin/", "/api/admin/nope",
		"/api/admin/status/", "/api/admin/setup/", "/api/admin/login/", "/api/admin/status/x",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			resp := adminRequest(t, handler, method, path, passwordBody("some password"))
			if resp.Code != http.StatusUnauthorized || !strings.HasPrefix(resp.Header().Get("WWW-Authenticate"), "Bearer ") {
				t.Errorf("%s %s status=%d challenge=%q, want the guard's 401", method, path, resp.Code, resp.Header().Get("WWW-Authenticate"))
			}
		}
	}
}

// The first visitor chooses the password from any address, but only by a Host
// that a page on another site cannot have: localhost, an IP address, or a name
// from ALLOWED_HOSTS. Without it a page could be made to reach a server on the
// visitor's own machine under its own name and set the password from there.
//
// A password that is too short shows that the Host was accepted without a hash
// being made: it is refused for its length, 400, where a refused Host is 403.
func TestSetupAnswersOnlyToTheHostsItAllows(t *testing.T) {
	handler := newTestSetupHandler(t, adminauth.WithAllowedHosts([]string{"nas.lan"}))
	const tooShort = "short"

	for _, host := range []string{"evil.example", "evil.example:8088", "127.0.0.1.evil.example", "localhost.evil.example", ""} {
		resp := adminRequest(t, handler, http.MethodPost, "/api/admin/setup", passwordBody(tooShort), withHost(host))
		if resp.Code != http.StatusForbidden {
			t.Errorf("setup with the Host %q status=%d, want 403 (body=%s)", host, resp.Code, resp.Body.String())
		}
		if msg, _ := fields(t, resp)["error"].(string); !strings.Contains(msg, "ALLOWED_HOSTS") {
			t.Errorf("setup with the Host %q: %q does not tell what to do", host, msg)
		}
	}
	for _, host := range []string{"nas.lan", "nas.lan:8088", "NAS.LAN", "localhost:8088", "127.0.0.1:8088", "[::1]:8088", "192.168.1.20:8088", "[fe80::1]:8088"} {
		resp := adminRequest(t, handler, http.MethodPost, "/api/admin/setup", passwordBody(tooShort), withHost(host))
		if resp.Code != http.StatusBadRequest {
			t.Errorf("setup with the Host %q status=%d, want 400 for the short password (body=%s)", host, resp.Code, resp.Body.String())
		}
	}
	if state, _ := adminState(t, handler); state != "setup" {
		t.Fatalf("refused requests changed the state to %q", state)
	}

	resp := adminRequest(t, handler, http.MethodPost, "/api/admin/setup", passwordBody("a long enough password"), withHost("nas.lan:8088"))
	if resp.Code != http.StatusCreated {
		t.Fatalf("setup by a name in ALLOWED_HOSTS status=%d, want 201 (body=%s)", resp.Code, resp.Body.String())
	}
}

// Of any number of first visitors exactly one sets the password. The others
// are told it is set, or that the server is busy; none of them is signed in.
func TestOnlyOneOfManyFirstVisitorsSetsThePassword(t *testing.T) {
	handler := newTestSetupHandler(t)
	const visitors = 12

	type result struct {
		password string
		resp     *httptest.ResponseRecorder
	}
	results := make([]result, visitors)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range results {
		results[i].password = fmt.Sprintf("password number %d, long enough", i)
		wg.Go(func() {
			<-start
			results[i].resp = adminRequest(t, handler, http.MethodPost, "/api/admin/setup", passwordBody(results[i].password))
		})
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, r := range results {
		switch r.resp.Code {
		case http.StatusCreated:
			if winner >= 0 {
				t.Fatalf("visitors %d and %d were both told the password was set", winner, i)
			}
			winner = i
		case http.StatusConflict, http.StatusServiceUnavailable:
			if strings.Contains(r.resp.Body.String(), "sqlsess_") {
				t.Errorf("visitor %d, answered %d, was handed a session", i, r.resp.Code)
			}
		default:
			t.Errorf("visitor %d status=%d, want 201, 409 or 503 (body=%s)", i, r.resp.Code, r.resp.Body.String())
		}
	}
	if winner < 0 {
		t.Fatal("no visitor set the password")
	}
	// Only the winner's password signs in. One loser is enough to show it: a
	// few more wrong passwords from the same address would be slowed down.
	loser := (winner + 1) % visitors
	if resp := adminRequest(t, handler, http.MethodPost, "/api/admin/login", passwordBody(results[loser].password)); resp.Code != http.StatusUnauthorized {
		t.Errorf("login with the password of visitor %d, who lost, status=%d, want 401", loser, resp.Code)
	}
	if resp := adminRequest(t, handler, http.MethodPost, "/api/admin/login", passwordBody(results[winner].password)); resp.Code != http.StatusOK {
		t.Errorf("login with the password of visitor %d, who won, status=%d, want 200", winner, resp.Code)
	}
}

// Nothing in the data directory holds the password but its hash.
func TestThePasswordIsKeptOnlyAsAHash(t *testing.T) {
	handler := newTestSetupHandler(t)
	password := "a password that must not be written down"
	if resp := adminRequest(t, handler, http.MethodPost, "/api/admin/setup", passwordBody(password)); resp.Code != http.StatusCreated {
		t.Fatalf("setup status=%d body=%s", resp.Code, resp.Body.String())
	}
	if resp := adminRequest(t, handler, http.MethodPost, "/api/admin/login", passwordBody(password)); resp.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", resp.Code, resp.Body.String())
	}
	found := false
	err := filepath.WalkDir(handler.dataDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(content), password) {
			t.Errorf("%s holds the password", path)
		}
		if filepath.Base(path) == passwordFile {
			found = strings.HasPrefix(string(content), "$argon2id$v=19$")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Error("the password file holds no argon2id hash")
	}
}

// The sign-in routes are no more open to other sites than the rest of the API.
// A page on another origin can send a "simple" request, with a form or plain
// text body, without asking first: it is refused as the wrong content type. Any
// other request it must ask permission for, and no answer grants it, so the
// browser never sends it.
func TestSignInRoutesGrantNoOtherSiteAnything(t *testing.T) {
	handler := newTestSetupHandler(t)
	foreign := []func(*http.Request){
		withHeader("Origin", "https://evil.example"), withHeader("Sec-Fetch-Site", "cross-site"),
	}
	body := passwordBody("a long enough password")

	assertPrivate := func(label string, resp *httptest.ResponseRecorder) {
		t.Helper()
		assertNoCORSHeaders(t, label, resp)
		if got := resp.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", label, got)
		}
		if resp.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: sets a cookie", label)
		}
	}

	for _, path := range []string{"/api/admin/setup", "/api/admin/login"} {
		for name, contentType := range map[string]string{
			"plain text": "text/plain", "plain text with a charset": "text/plain; charset=utf-8",
			"a form": "application/x-www-form-urlencoded", "a multipart form": "multipart/form-data; boundary=x",
			"JSON that is not": "application/jsonp", "JSON with another charset": "application/json; charset=latin1",
			"nothing": "",
		} {
			options := append([]func(*http.Request){}, foreign...)
			if contentType == "" {
				options = append(options, withoutHeader("Content-Type"))
			} else {
				options = append(options, withHeader("Content-Type", contentType))
			}
			resp := adminRequest(t, handler, http.MethodPost, path, body, options...)
			if resp.Code != http.StatusUnsupportedMediaType {
				t.Errorf("POST %s as %s status=%d, want 415 (body=%s)", path, name, resp.Code, resp.Body.String())
			}
			assertPrivate("POST "+path+" as "+name, resp)
		}
	}
	if state, _ := adminState(t, handler); state != "setup" {
		t.Fatalf("a refused request changed the state to %q", state)
	}

	for _, path := range []string{"/api/admin/status", "/api/admin/setup", "/api/admin/login", "/api/admin/logout", "/api/admin/password"} {
		options := append([]func(*http.Request){
			withHeader("Access-Control-Request-Method", "POST"),
			withHeader("Access-Control-Request-Headers", "authorization,content-type"),
		}, foreign...)
		resp := adminRequest(t, handler, http.MethodOptions, path, "", options...)
		if resp.Code == http.StatusOK || resp.Code == http.StatusNoContent {
			t.Errorf("OPTIONS %s status=%d: a preflight must not succeed", path, resp.Code)
		}
		assertPrivate("OPTIONS "+path, resp)
	}

	for _, path := range []string{"/api/admin/status", "/api/admin/setup", "/api/admin/login"} {
		resp := adminRequest(t, handler, http.MethodGet, path, "", foreign...)
		assertPrivate("GET "+path, resp)
		if got := resp.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s: X-Content-Type-Options = %q, want nosniff", path, got)
		}
	}
}
