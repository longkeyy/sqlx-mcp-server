package adminauth

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoadChecksTheConfiguredToken(t *testing.T) {
	dir := t.TempDir()
	for name, token := range map[string]string{
		"too short":       "short",
		"a space inside":  "admin token with spaces",
		"not ascii":       "admin-token-with-é-in-it-123",
		"a control char":  "admin-token-\x01-in-it-12345",
		"fifteen letters": strings.Repeat("a", MinTokenLength-1),
	} {
		if _, err := Load(token, dir); err == nil {
			t.Errorf("%s: the token was accepted", name)
		}
	}
	for name, token := range map[string]string{
		"sixteen letters": strings.Repeat("a", MinTokenLength),
		"padded":          "  " + adminToken + "\n",
	} {
		if _, err := Load(token, dir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLoadNeedsATokenOrAPlaceForThePassword(t *testing.T) {
	if _, err := Load("", ""); err == nil {
		t.Error("no token and no data directory were accepted: the password would have nowhere to live")
	}
	if _, err := Load("  ", " "); err == nil {
		t.Error("a blank token and a blank data directory were accepted")
	}
	if _, err := Load("", t.TempDir()); err != nil {
		t.Errorf("no token and a data directory: %v", err)
	}
	g, err := Load(adminToken, "")
	if err != nil {
		t.Fatalf("a token and no data directory: %v", err)
	}
	// Without a directory there is no file, and never one in the working
	// directory.
	if snap := g.file.read(); snap.state != fileAbsent {
		t.Errorf("the state is %v, want absent", snap.state)
	}
	if g.file.path != "" {
		t.Errorf("the path is %q, want none", g.file.path)
	}
}

func TestSetupIsOpenUntilSomethingIsConfigured(t *testing.T) {
	for name, tc := range map[string]struct {
		configured string
		prepare    func(t *testing.T, dir string)
		want       bool
	}{
		"nothing configured":         {"", nil, true},
		"only ADMIN_TOKEN":           {adminToken, nil, false},
		"a password":                 {"", func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, false},
		"an empty file":              {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "") }, false},
		"a file with garbage":        {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "garbage\n") }, false},
		"a directory in its place":   {"", func(t *testing.T, dir string) { putPasswordDir(t, dir) }, false},
		"a password and ADMIN_TOKEN": {adminToken, func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, false},
	} {
		dir := t.TempDir()
		if tc.prepare != nil {
			tc.prepare(t, dir)
		}
		h := newHarnessIn(t, dir, tc.configured)
		if got := h.guard.SetupOpen(); got != tc.want {
			t.Errorf("%s: SetupOpen = %v, want %v", name, got, tc.want)
		}
	}
}

func putPasswordFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, PasswordFileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func putPasswordDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, PasswordFileName), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestGuardRefusesRequestsWithoutCredentials(t *testing.T) {
	h := newHarness(t, adminToken)
	rep := h.do(http.MethodGet, "/api/ping", "")
	if rep.code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rep.code)
	}
	if got := rep.header.Get("WWW-Authenticate"); got != `Bearer realm="sql-mcp-admin"` {
		t.Errorf("WWW-Authenticate = %q", got)
	}
	if msg := rep.errorMessage(t); !strings.Contains(msg, "required") {
		t.Errorf("error = %q", msg)
	}
}

func TestGuardRefusesInvalidCredentials(t *testing.T) {
	h := newHarness(t, adminToken)
	session := h.mustLogin(adminToken)
	for name, token := range map[string]string{
		"a wrong token":               "admin-token-for-tests-9999",
		"a token that is a prefix":    adminToken[:len(adminToken)-1],
		"a session that never was":    sessionPrefix + strings.Repeat("0", 2*sessionBytes),
		"a session with a letter off": flipLast(session),
		"the digest of a session":     strings.TrimPrefix(session, sessionPrefix),
		"garbage":                     "x",
	} {
		rep := h.do(http.MethodGet, "/api/ping", "", bearer(token))
		if rep.code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rep.code)
			continue
		}
		if got := rep.header.Get("WWW-Authenticate"); got != `Bearer realm="sql-mcp-admin", error="invalid_token"` {
			t.Errorf("%s: WWW-Authenticate = %q", name, got)
		}
	}
}

// flipLast changes the last character of a hex string to another hex digit.
func flipLast(s string) string {
	last := "0"
	if s[len(s)-1] == '0' {
		last = "1"
	}
	return s[:len(s)-1] + last
}

func TestGuardReadsTheTokenOnlyFromTheAuthorizationHeader(t *testing.T) {
	h := newHarness(t, adminToken)
	session := h.mustLogin(adminToken)
	for _, token := range []string{adminToken, session} {
		for name, options := range map[string][]requestOption{
			"a query parameter": nil,
			"a cookie":          {header("Cookie", "token="+token)},
			"another header":    {header("X-Admin-Token", token)},
			"basic auth":        {header("Authorization", "Basic "+token)},
			"a bare value":      {header("Authorization", token)},
		} {
			path := "/api/ping"
			if name == "a query parameter" {
				path += "?token=" + token
			}
			if rep := h.do(http.MethodGet, path, "", options...); rep.code != http.StatusUnauthorized {
				t.Errorf("%s: status = %d, want 401", name, rep.code)
			}
		}
		// The scheme is case-insensitive, and the value may have blanks around it.
		for _, value := range []string{"bearer " + token, "BEARER   " + token + "  "} {
			if rep := h.do(http.MethodGet, "/api/ping", "", header("Authorization", value)); rep.code != http.StatusOK {
				t.Errorf("%q: status = %d, want 200", value, rep.code)
			}
		}
	}
}

func TestAdminTokenAndSessionsOpenTheGuardedRoutes(t *testing.T) {
	h := newHarness(t, adminToken)
	if !h.works(adminToken) {
		t.Fatal("the admin token does not open the API")
	}
	session := h.mustLogin(adminToken)
	if session == adminToken || !strings.HasPrefix(session, sessionPrefix) {
		t.Fatalf("login returned %q", session)
	}
	if !h.works(session) {
		t.Fatal("the session does not open the API")
	}
	// The token the guard was started with is no session, and a session is no
	// admin token: neither opens the routes of the other kind.
	if h.guard.isAdminToken(session) {
		t.Error("a session is taken for the admin token")
	}
}

func TestASessionLastsADay(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	h.clock.Advance(sessionTTL - time.Second)
	if !h.works(session) {
		t.Fatal("the session ended early")
	}
	h.clock.Advance(time.Second)
	if h.works(session) {
		t.Fatal("the session outlived its day")
	}
	if !h.works(h.mustLogin(goodPassword)) {
		t.Fatal("signing in again does not give a working session")
	}
}

// The password file is what a session was a proof of. When it changes, from
// this process or another, every session ends.
func TestSessionsEndWhenThePasswordFileChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"another password": func(t *testing.T, dir string) { writeHash(t, dir, otherPassword) },
		"the file is removed": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, PasswordFileName)); err != nil {
				t.Fatal(err)
			}
		},
		"the file is emptied": func(t *testing.T, dir string) { putPasswordFile(t, dir, "") },
		"the file is damaged": func(t *testing.T, dir string) { putPasswordFile(t, dir, "not a hash\n") },
		"a directory takes its place": func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, PasswordFileName)); err != nil {
				t.Fatal(err)
			}
			putPasswordDir(t, dir)
		},
	} {
		h := newHarness(t, adminToken)
		writeHash(t, h.dir, goodPassword)
		first, second := h.mustLogin(goodPassword), h.mustLogin(adminToken)
		if !h.works(first) || !h.works(second) {
			t.Fatalf("%s: the sessions do not work before the change", name)
		}
		change(t, h.dir)
		if h.works(first) || h.works(second) {
			t.Errorf("%s: a session survived the change", name)
		}
		if !h.works(adminToken) {
			t.Errorf("%s: the admin token stopped working", name)
		}
	}
}

func TestRewritingTheSameHashKeepsTheSessions(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	data, err := os.ReadFile(h.passwordFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.passwordFile(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if !h.works(session) {
		t.Fatal("restoring the same file ended the session")
	}
}

// A session that ADMIN_TOKEN started while there was no password file ends
// when a password appears: the file is what it was issued against.
func TestSessionsOfAdminTokenEndWhenAPasswordAppears(t *testing.T) {
	h := newHarness(t, adminToken)
	session := h.mustLogin(adminToken)
	if !h.works(session) {
		t.Fatal("the session does not work with no password file")
	}
	writeHash(t, h.dir, goodPassword)
	if h.works(session) {
		t.Fatal("the session survived the password being set")
	}
	if !h.works(adminToken) {
		t.Fatal("the admin token stopped working")
	}
}

func TestLoggingOutEndsOnlyThatSession(t *testing.T) {
	h := newHarness(t, "")
	first := h.mustSetup(goodPassword)
	second := h.mustLogin(goodPassword)
	rep := h.do(http.MethodPost, logoutPath, "", bearer(first))
	if rep.code != http.StatusNoContent || rep.body != "" {
		t.Fatalf("logout = %d %q, want 204 with no body", rep.code, rep.body)
	}
	if h.works(first) {
		t.Error("the session still works after logout")
	}
	if !h.works(second) {
		t.Error("logging out one session ended another")
	}
}

func TestLoggingOutWithTheAdminTokenChangesNothing(t *testing.T) {
	h := newHarness(t, adminToken)
	session := h.mustLogin(adminToken)
	if rep := h.do(http.MethodPost, logoutPath, "", bearer(adminToken)); rep.code != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204", rep.code)
	}
	if !h.works(adminToken) || !h.works(session) {
		t.Fatal("logging out with the admin token ended something")
	}
}

// Only the exact status, setup and login paths are public. Everything else
// under /api/admin/ is behind the guard, the sign-in routes included when
// spelled another way.
func TestOnlyThreeAdminPathsArePublic(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	for _, path := range []string{
		"/api/admin", "/api/admin/", "/api/admin/status/", "/api/admin/setup/", "/api/admin/login/",
		"/api/admin/Status", "/api/admin/status/x", "/api/admin/unknown",
		"/api/admin/logout/", "/api/admin/password/",
	} {
		if rep := h.do(http.MethodGet, path, ""); rep.code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: status = %d, want 401", path, rep.code)
		}
		if rep := h.do(http.MethodGet, path, "", bearer(session)); rep.code != http.StatusNotFound {
			t.Errorf("%s with a session: status = %d, want 404", path, rep.code)
		}
	}
	// logout and password need credentials too.
	for _, path := range []string{logoutPath, passwordPath} {
		if rep := h.do(http.MethodPost, path, "{}"); rep.code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: status = %d, want 401", path, rep.code)
		}
	}
	for _, path := range []string{statusPath, setupPath, loginPath} {
		if rep := h.do(http.MethodPost, path, "{}"); rep.code == http.StatusUnauthorized {
			t.Errorf("%s asks for credentials", path)
		}
	}
}

func TestANilLoggerKeepsTheDefault(t *testing.T) {
	g, err := Load("", t.TempDir(), WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	if g.logger == nil {
		t.Fatal("WithLogger(nil) left the guard without a logger")
	}
}

// Only tests choose a cheaper hash: a guard that is loaded without options
// makes the one that is meant to be used.
func TestAGuardHashesAtTheDefaultCost(t *testing.T) {
	g, err := Load("", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if g.cost != defaultCost {
		t.Errorf("cost = %+v, want %+v", g.cost, defaultCost)
	}
}

func TestTheAllowedHostsAreCopied(t *testing.T) {
	hosts := []string{"nas.lan"}
	h := newHarness(t, "", WithAllowedHosts(hosts))
	hosts[0] = "evil.example"
	if rep := h.do(http.MethodPost, setupPath, pw(goodPassword), host("evil.example")); rep.code != http.StatusForbidden {
		t.Fatalf("a change to the caller's list changed the guard's: status = %d, want 403", rep.code)
	}
	if rep := h.do(http.MethodPost, setupPath, pw(goodPassword), host("nas.lan")); rep.code != http.StatusCreated {
		t.Fatalf("the listed name: status = %d %s, want 201", rep.code, rep.body)
	}
}

func TestMiddlewareNeedsAHandler(t *testing.T) {
	g, err := Load(adminToken, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Middleware(nil) did not panic")
		}
	}()
	g.Middleware(nil)
}

// A password cannot be chosen that is the MCP token, but AUTH_TOKEN can be set
// to the password afterwards. Every MCP client would then sign in to the
// management UI, so the server does not start.
func TestLoadRefusesAStoredPasswordThatIsTheMCPToken(t *testing.T) {
	const token = "the-mcp-token-of-this-server"
	dir := t.TempDir()
	writeHash(t, dir, token)

	for name, tc := range map[string]struct {
		configured string
		option     Option
	}{
		"the token":                 {"", WithMCPToken(token)},
		"the token with blanks":     {"", WithMCPToken("  " + token + "\n")},
		"the token and ADMIN_TOKEN": {adminToken, WithMCPToken(token)},
	} {
		_, err := Load(tc.configured, dir, tc.option)
		if err == nil {
			t.Errorf("%s: Load accepted a password that is the MCP token", name)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "AUTH_TOKEN") || !strings.Contains(msg, filepath.Join(dir, PasswordFileName)) || strings.Contains(msg, token) {
			t.Errorf("%s: error = %q; want it to name AUTH_TOKEN and the file, and not the password", name, msg)
		}
		// The way out is in the message, for the directory this server uses.
		if want := "sql-mcp admin reset-password --password-stdin --data-dir " + strconv.Quote(dir); !strings.Contains(msg, want) {
			t.Errorf("%s: error = %q; want it to say how to choose another password: %s", name, msg, want)
		}
	}

	bad := t.TempDir()
	putPasswordFile(t, bad, "garbage\n")
	for name, tc := range map[string]struct {
		dir string
		opt Option
	}{
		"another MCP token":               {dir, WithMCPToken("another-token-for-the-mcp")},
		"a blank MCP token":               {dir, WithMCPToken("  ")},
		"no MCP token":                    {dir, WithMCPToken("")},
		"a password file that is damaged": {bad, WithMCPToken(token)},
		"no password":                     {t.TempDir(), WithMCPToken(token)},
	} {
		if _, err := Load("", tc.dir, tc.opt); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheGuardSaysWhatItHolds(t *testing.T) {
	tooMuchMemory := "$argon2id$v=19$m=4194304,t=3,p=2$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5\n"
	for name, tc := range map[string]struct {
		configured string
		prepare    func(t *testing.T, dir string)
		wantToken  bool
		want       PasswordState
	}{
		"nothing":                  {"", nil, false, PasswordNone},
		"only ADMIN_TOKEN":         {adminToken, nil, true, PasswordNone},
		"a password":               {"", func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, false, PasswordSet},
		"a password and the token": {adminToken, func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, true, PasswordSet},
		"an empty file":            {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "") }, false, PasswordUnusable},
		"garbage":                  {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "garbage\n") }, false, PasswordUnusable},
		"two lines": {"", func(t *testing.T, dir string) {
			writeHash(t, dir, goodPassword)
			f, err := os.OpenFile(filepath.Join(dir, PasswordFileName), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString("second line\n"); err != nil {
				t.Fatal(err)
			}
		}, false, PasswordUnusable},
		"a hash that asks for too much": {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, tooMuchMemory) }, false, PasswordUnusable},
		"a directory in its place":      {"", func(t *testing.T, dir string) { putPasswordDir(t, dir) }, false, PasswordUnusable},
	} {
		dir := t.TempDir()
		if tc.prepare != nil {
			tc.prepare(t, dir)
		}
		g, err := Load(tc.configured, dir)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g.HasAdminToken() != tc.wantToken {
			t.Errorf("%s: HasAdminToken = %v, want %v", name, g.HasAdminToken(), tc.wantToken)
		}
		if want := filepath.Join(dir, PasswordFileName); g.PasswordPath() != want {
			t.Errorf("%s: PasswordPath = %q, want %q", name, g.PasswordPath(), want)
		}
		state, problem := g.Password()
		if state != tc.want {
			t.Errorf("%s: Password = %v, want %v", name, state, tc.want)
		}
		switch {
		case state == PasswordUnusable && (problem == nil || !strings.Contains(problem.Error(), PasswordFileName)):
			t.Errorf("%s: the problem is %v; want one that names the file", name, problem)
		case state != PasswordUnusable && problem != nil:
			t.Errorf("%s: a problem with a usable state: %v", name, problem)
		}
	}

	// Without a data directory there is no file to name.
	g, err := Load(adminToken, "")
	if err != nil {
		t.Fatal(err)
	}
	if state, problem := g.Password(); state != PasswordNone || problem != nil || g.PasswordPath() != "" {
		t.Errorf("no directory: %v, %v, %q", state, problem, g.PasswordPath())
	}
}
