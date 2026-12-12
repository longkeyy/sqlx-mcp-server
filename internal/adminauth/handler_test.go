package adminauth

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		configured string
		prepare    func(t *testing.T, dir string)
		state      string
		password   bool
	}{
		"nothing is set":             {"", nil, "setup", false},
		"only ADMIN_TOKEN":           {adminToken, nil, "ready", false},
		"a password":                 {"", func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, "ready", true},
		"a password and ADMIN_TOKEN": {adminToken, func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }, "ready", true},
		"an empty file":              {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "") }, "ready", true},
		"a damaged file":             {"", func(t *testing.T, dir string) { putPasswordFile(t, dir, "garbage") }, "ready", true},
		"a directory in its place":   {"", func(t *testing.T, dir string) { putPasswordDir(t, dir) }, "ready", true},
	} {
		dir := t.TempDir()
		if tc.prepare != nil {
			tc.prepare(t, dir)
		}
		h := newHarnessIn(t, dir, tc.configured)
		rep := h.do(http.MethodGet, statusPath, "")
		if rep.code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", name, rep.code)
			continue
		}
		fields := rep.fields(t)
		if len(fields) != 2 || fields["state"] != tc.state || fields["password"] != tc.password {
			t.Errorf("%s: body = %s, want state %q and password %v", name, rep.body, tc.state, tc.password)
		}
	}
}

func TestStatusFollowsSetup(t *testing.T) {
	h := newHarness(t, "")
	if got := h.do(http.MethodGet, statusPath, "").fields(t)["state"]; got != "setup" {
		t.Fatalf("state = %v before setup", got)
	}
	h.mustSetup(goodPassword)
	fields := h.do(http.MethodGet, statusPath, "").fields(t)
	if fields["state"] != "ready" || fields["password"] != true {
		t.Fatalf("after setup: %v", fields)
	}
}

func TestMethodsOfTheSignInRoutes(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	for path, allow := range map[string]string{
		statusPath: http.MethodGet, setupPath: http.MethodPost, loginPath: http.MethodPost,
		logoutPath: http.MethodPost, passwordPath: http.MethodPost,
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions} {
			if method == allow {
				continue
			}
			rep := h.do(method, path, "", bearer(session))
			if rep.code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status = %d, want 405", method, path, rep.code)
			}
			if got := rep.header.Get("Allow"); got != allow {
				t.Errorf("%s %s: Allow = %q, want %q", method, path, got, allow)
			}
		}
	}
}

// No answer may be cached, sniffed or opened to another origin. The routes take
// a Bearer header and no cookie, so there is nothing for a cross-site page to
// ride on, and no answer says otherwise.
func TestEveryAnswerIsPrivateAndPlain(t *testing.T) {
	h := newHarness(t, "")
	answers := map[string]reply{}
	answers["status"] = h.do(http.MethodGet, statusPath, "")
	answers["setup from another host"] = h.do(http.MethodPost, setupPath, pw(goodPassword), host("evil.example"))
	answers["setup of the wrong type"] = h.do(http.MethodPost, setupPath, pw(goodPassword), contentType("text/plain"))
	answers["setup too short"] = h.do(http.MethodPost, setupPath, pw("short"))
	answers["setup by the wrong method"] = h.do(http.MethodGet, setupPath, "")
	answers["setup too large"] = h.do(http.MethodPost, setupPath, strings.Repeat("x", maxBodyBytes+1))
	answers["setup"] = h.do(http.MethodPost, setupPath, pw(goodPassword))
	answers["setup again"] = h.do(http.MethodPost, setupPath, pw(goodPassword))
	session := answers["setup"].token(t)
	answers["wrong password"] = h.login("a wrong password")
	answers["login"] = h.login(goodPassword)
	answers["without credentials"] = h.do(http.MethodGet, "/api/ping", "")
	answers["unknown path"] = h.do(http.MethodGet, "/api/admin/unknown", "", bearer(session))
	answers["wrong current password"] = h.do(http.MethodPost, passwordPath, change("a wrong password", otherPassword), bearer(session))
	for range freeFailures + 1 {
		answers["locked"] = h.login("a wrong password")
	}
	h.clock.Advance(lockCap)
	release := fillSlot(t, h.guard)
	answers["busy"] = h.login(goodPassword)
	release()
	answers["password changed"] = h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	answers["logout"] = h.do(http.MethodPost, logoutPath, "", bearer(answers["password changed"].token(t)))

	codes := map[int]bool{}
	for name, rep := range answers {
		codes[rep.code] = true
		if got := rep.header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s (%d): Cache-Control = %q", name, rep.code, got)
		}
		if got := rep.header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s (%d): X-Content-Type-Options = %q", name, rep.code, got)
		}
		for key := range rep.header {
			if strings.HasPrefix(strings.ToLower(key), "access-control-") {
				t.Errorf("%s (%d): the answer carries %s", name, rep.code, key)
			}
		}
		if rep.code != http.StatusNoContent && !strings.HasPrefix(rep.header.Get("Content-Type"), "application/json") {
			t.Errorf("%s (%d): Content-Type = %q", name, rep.code, rep.header.Get("Content-Type"))
		}
	}
	for _, code := range []int{200, 201, 204, 400, 401, 403, 404, 405, 409, 413, 415, 429, 503} {
		if !codes[code] {
			t.Errorf("no answer in the matrix has status %d", code)
		}
	}
}

// What the three routes that read JSON refuse before they look at a password.
func TestJSONRoutesRefuseBadRequests(t *testing.T) {
	type route struct {
		path  string
		valid string
		setup func(t *testing.T) (*harness, []requestOption)
	}
	routes := map[string]route{
		"setup": {setupPath, pw(goodPassword), func(t *testing.T) (*harness, []requestOption) {
			return newHarness(t, ""), nil
		}},
		"login": {loginPath, pw(goodPassword), func(t *testing.T) (*harness, []requestOption) {
			h := newHarness(t, "")
			h.mustSetup(goodPassword)
			return h, nil
		}},
		"password": {passwordPath, change(goodPassword, otherPassword), func(t *testing.T) (*harness, []requestOption) {
			h := newHarness(t, "")
			return h, []requestOption{bearer(h.mustSetup(goodPassword))}
		}},
	}
	for name, r := range routes {
		for what, tc := range map[string]struct {
			body    string
			options []requestOption
			code    int
		}{
			"no content type":        {r.valid, []requestOption{contentType("")}, 415},
			"text/plain":             {r.valid, []requestOption{contentType("text/plain")}, 415},
			"a form":                 {r.valid, []requestOption{contentType("application/x-www-form-urlencoded")}, 415},
			"a multipart form":       {r.valid, []requestOption{contentType("multipart/form-data; boundary=x")}, 415},
			"json-patch":             {r.valid, []requestOption{contentType("application/json-patch+json")}, 415},
			"text/json":              {r.valid, []requestOption{contentType("text/json")}, 415},
			"a longer subtype":       {r.valid, []requestOption{contentType("application/jsonx")}, 415},
			"another charset":        {r.valid, []requestOption{contentType("application/json; charset=iso-8859-1")}, 415},
			"a content type of junk": {r.valid, []requestOption{contentType("json")}, 415},
			"two content types": {r.valid, []requestOption{func(req *http.Request) {
				req.Header.Add("Content-Type", "application/json")
			}}, 415},
			"an empty body":        {"", nil, 400},
			"not JSON":             {"password=x", nil, 400},
			"an unfinished object": {`{"password": "x`, nil, 400},
			"an array":             {`[]`, nil, 400},
			"a string":             {`"x"`, nil, 400},
			"a number as password": {`{"password": 1, "current": 1, "new": 1}`, nil, 400},
			"an unknown field":     {strings.TrimSuffix(r.valid, "}") + `,"admin":true}`, nil, 400},
			"two objects":          {r.valid + r.valid, nil, 400},
			"garbage after it":     {r.valid + " x", nil, 400},
			"a body too large":     {`{"password": "` + strings.Repeat("a", maxBodyBytes) + `"}`, nil, 413},
		} {
			h, auth := r.setup(t)
			rep := h.do(http.MethodPost, r.path, tc.body, append(append([]requestOption{}, auth...), tc.options...)...)
			if rep.code != tc.code {
				t.Errorf("%s, %s: status = %d %s, want %d", name, what, rep.code, rep.body, tc.code)
			}
			if strings.Contains(rep.body, `"token"`) {
				t.Errorf("%s, %s: the refusal carries a token", name, what)
			}
			if tc.code == 400 && !strings.Contains(rep.body, "invalid JSON body") {
				t.Errorf("%s, %s: the message is %s, want the fixed one", name, what, rep.body)
			}
		}
		// A charset of UTF-8, in any case, and a media type in capitals are JSON.
		for _, ct := range []string{"application/json; charset=utf-8", "application/json;charset=UTF-8", "APPLICATION/JSON"} {
			h, auth := r.setup(t)
			rep := h.do(http.MethodPost, r.path, r.valid, append(append([]requestOption{}, auth...), contentType(ct))...)
			if rep.code != http.StatusOK && rep.code != http.StatusCreated {
				t.Errorf("%s with %q: status = %d %s", name, ct, rep.code, rep.body)
			}
		}
	}
}

func TestSetupSetsThePasswordAndSignsIn(t *testing.T) {
	h := newHarness(t, "")
	rep := h.do(http.MethodPost, setupPath, pw(goodPassword))
	if rep.code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rep.code, rep.body)
	}
	token := rep.token(t)
	if !strings.HasPrefix(token, sessionPrefix) {
		t.Errorf("token = %q", token)
	}
	if got, want := rep.text(t, "expires_at"), h.clock.Now().Add(sessionTTL).UTC().Format(time.RFC3339); got != want {
		t.Errorf("expires_at = %q, want %q", got, want)
	}
	if !h.works(token) {
		t.Error("the session setup returns does not work")
	}

	data, err := os.ReadFile(h.passwordFile())
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.HasPrefix(content, "$argon2id$v=19$m=") || !strings.HasSuffix(content, "\n") || strings.Count(content, "\n") != 1 {
		t.Errorf("the file holds %q, want one PHC line", content)
	}
	if strings.Contains(content, goodPassword) {
		t.Error("the file holds the password")
	}
	if ok, err := verifyPassword(strings.TrimSpace(content), goodPassword); !ok || err != nil {
		t.Errorf("the hash does not check against the password: %v, %v", ok, err)
	}
	if h.guard.SetupOpen() {
		t.Error("setup is still open")
	}
	if !strings.Contains(h.logs.String(), "192.0.2.1") {
		t.Errorf("the log does not say who set the password: %q", h.logs.String())
	}
	if !h.works(h.mustLogin(goodPassword)) {
		t.Error("the password does not sign in afterwards")
	}
}

func TestSetupRefusals(t *testing.T) {
	long := strings.Repeat("a", MaxPasswordLength+1)
	cases := map[string]struct {
		configured string
		prepare    func(t *testing.T, dir string)
		options    []Option
		body       string
		request    []requestOption
		code       int
		fresh      bool // no password file may exist afterwards
	}{
		"already set":        {code: 409, body: pw(otherPassword), prepare: func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }},
		"ADMIN_TOKEN is set": {code: 409, body: pw(goodPassword), configured: adminToken, fresh: true},
		// Setup being closed is the first thing said, whatever the password is.
		"already set, short password":        {code: 409, body: pw("short"), prepare: func(t *testing.T, dir string) { writeHash(t, dir, goodPassword) }},
		"ADMIN_TOKEN is set, short password": {code: 409, body: pw("short"), configured: adminToken, fresh: true},
		"an empty file":                      {code: 409, body: pw(goodPassword), prepare: func(t *testing.T, dir string) { putPasswordFile(t, dir, "") }},
		"a damaged file":                     {code: 409, body: pw(goodPassword), prepare: func(t *testing.T, dir string) { putPasswordFile(t, dir, "garbage") }},
		"a directory in its place":           {code: 409, body: pw(goodPassword), prepare: func(t *testing.T, dir string) { putPasswordDir(t, dir) }},
		"too short":                          {code: 400, body: pw("only nine"), fresh: true},
		"too long":                           {code: 400, body: pw(long), fresh: true},
		"no password":                        {code: 400, body: `{}`, fresh: true},
		"the MCP token":                      {code: 400, body: pw(mcpToken), options: []Option{WithMCPToken(mcpToken)}, fresh: true},
		"a name for the host":                {code: 403, body: pw(goodPassword), request: []requestOption{host("evil.example")}, fresh: true},
		"no host":                            {code: 403, body: pw(goodPassword), request: []requestOption{host("")}, fresh: true},
		"the wrong method":                   {code: 405, body: "", request: []requestOption{func(r *http.Request) { r.Method = http.MethodPut }}, fresh: true},
		"the wrong type":                     {code: 415, body: pw(goodPassword), request: []requestOption{contentType("text/plain")}, fresh: true},
		"a body too large":                   {code: 413, body: strings.Repeat("x", maxBodyBytes+1), fresh: true},
	}
	// Each refusal comes before any hash is computed, so it still answers when
	// every derivation would be turned away.
	for _, busy := range []bool{false, true} {
		for name, tc := range cases {
			dir := t.TempDir()
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			before, beforeErr := os.ReadFile(h2path(dir))
			h := newHarnessIn(t, dir, tc.configured, tc.options...)
			if busy {
				defer fillSlot(t, h.guard)()
			}
			rep := h.do(http.MethodPost, setupPath, tc.body, tc.request...)
			if rep.code != tc.code {
				t.Errorf("%s (busy %v): status = %d %s, want %d", name, busy, rep.code, rep.body, tc.code)
			}
			if strings.Contains(rep.body, `"token"`) {
				t.Errorf("%s (busy %v): the refusal carries a token", name, busy)
			}
			after, afterErr := os.ReadFile(h2path(dir))
			if tc.fresh && afterErr == nil {
				t.Errorf("%s (busy %v): a password file was written", name, busy)
			}
			if !tc.fresh && tc.prepare != nil && string(before) != string(after) {
				t.Errorf("%s (busy %v): the password file changed (%v, %v)", name, busy, beforeErr, afterErr)
			}
		}
	}
}

func h2path(dir string) string { return dir + string(os.PathSeparator) + PasswordFileName }

func TestSetupUnderLoadIsTurnedAway(t *testing.T) {
	h := newHarness(t, "")
	release := fillSlot(t, h.guard)
	defer release()
	rep := h.do(http.MethodPost, setupPath, pw(goodPassword))
	if rep.code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rep.code)
	}
	if got := rep.header.Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if _, err := os.Stat(h.passwordFile()); err == nil {
		t.Error("the refused request left a password file")
	}
	if !h.guard.SetupOpen() {
		t.Error("a refused request closed setup")
	}
	release()
	if rep := h.do(http.MethodPost, setupPath, pw(goodPassword)); rep.code != http.StatusCreated {
		t.Fatalf("after the load is gone: status = %d, want 201", rep.code)
	}
}

func TestSetupChecksTheHost(t *testing.T) {
	for _, tc := range []struct {
		host    string
		allowed []string
		code    int
	}{
		{"localhost:8088", nil, 201},
		{"LOCALHOST", nil, 201},
		{"127.0.0.1:8088", nil, 201},
		{"[::1]:8088", nil, 201},
		{"192.168.1.5:8088", nil, 201},
		{"[2001:db8::1]:8088", nil, 201},
		{"evil.example", nil, 403},
		{"evil.example:8088", nil, 403},
		{"nas.lan:8088", nil, 403},
		{"localhost.evil.example", nil, 403},
		{"", nil, 403},
		{"nas.lan:8088", []string{"nas.lan"}, 201},
		{"NAS.LAN", []string{"nas.lan"}, 201},
		{"nas.lan:8088", []string{"nas.lan:9090"}, 403},
		{"other.lan", []string{"nas.lan"}, 403},
	} {
		h := newHarness(t, "", WithAllowedHosts(tc.allowed))
		rep := h.do(http.MethodPost, setupPath, pw(goodPassword), host(tc.host))
		if rep.code != tc.code {
			t.Errorf("Host %q with %q: status = %d %s, want %d", tc.host, tc.allowed, rep.code, rep.body, tc.code)
			continue
		}
		if tc.code == 403 {
			if !strings.Contains(rep.errorMessage(t), "ALLOWED_HOSTS") {
				t.Errorf("Host %q: the message %q does not name ALLOWED_HOSTS", tc.host, rep.errorMessage(t))
			}
			if !strings.Contains(h.logs.String(), "192.0.2.1") {
				t.Errorf("Host %q: the log does not say who was refused: %q", tc.host, h.logs.String())
			}
			if !h.guard.SetupOpen() {
				t.Errorf("Host %q: a refused request closed setup", tc.host)
			}
		}
	}
}

// Only setup looks at the Host; signing in does not, so a page opened by name
// from the address the password was set at still signs in.
func TestOnlySetupChecksTheHost(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	if rep := h.login(goodPassword, host("nas.lan:8088")); rep.code != http.StatusOK {
		t.Fatalf("login from another host = %d, want 200", rep.code)
	}
	if rep := h.do(http.MethodGet, statusPath, "", host("nas.lan:8088")); rep.code != http.StatusOK {
		t.Fatalf("status from another host = %d, want 200", rep.code)
	}
}

func TestSetupFailsWithoutLeakingThePath(t *testing.T) {
	h := newHarness(t, "")
	if err := os.RemoveAll(h.dir); err != nil {
		t.Fatal(err)
	}
	rep := h.do(http.MethodPost, setupPath, pw(goodPassword))
	if rep.code != http.StatusInternalServerError {
		t.Fatalf("status = %d %s, want 500", rep.code, rep.body)
	}
	if strings.Contains(rep.body, h.dir) || strings.Contains(rep.body, PasswordFileName) {
		t.Errorf("the answer names the path: %s", rep.body)
	}
	if !strings.Contains(h.logs.String(), PasswordFileName) {
		t.Errorf("the log does not say what failed: %q", h.logs.String())
	}
	if !h.guard.SetupOpen() {
		t.Error("a failed setup closed setup")
	}
}

func TestConcurrentSetupsHaveOneWinner(t *testing.T) {
	h := newHarness(t, "")
	const n = 30
	passwords := make([]string, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		passwords[i] = fmt.Sprintf("password number %02d here", i)
		wg.Go(func() { codes[i] = h.do(http.MethodPost, setupPath, pw(passwords[i])).code })
	}
	wg.Wait()

	winner := -1
	for i, code := range codes {
		switch code {
		case http.StatusCreated:
			if winner >= 0 {
				t.Fatalf("two setups succeeded: %d and %d", winner, i)
			}
			winner = i
		case http.StatusConflict, http.StatusServiceUnavailable:
		default:
			t.Errorf("setup %d: status = %d", i, code)
		}
	}
	if winner < 0 {
		t.Fatal("no setup succeeded")
	}
	data, err := os.ReadFile(h.passwordFile())
	if err != nil {
		t.Fatal(err)
	}
	for i, password := range passwords {
		ok, err := verifyPassword(strings.TrimSpace(string(data)), password)
		if err != nil || ok != (i == winner) {
			t.Errorf("password %d checks as %v, %v; the winner is %d", i, ok, err, winner)
		}
	}
}

func TestLoginSignsIn(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	h.clock.Advance(time.Hour)
	rep := h.login(goodPassword)
	if rep.code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rep.code, rep.body)
	}
	token := rep.token(t)
	if !strings.HasPrefix(token, sessionPrefix) || !h.works(token) {
		t.Errorf("token %q does not sign in", token)
	}
	if got, want := rep.text(t, "expires_at"), h.clock.Now().Add(sessionTTL).UTC().Format(time.RFC3339); got != want {
		t.Errorf("expires_at = %q, want %q", got, want)
	}
	if other := h.mustLogin(goodPassword); other == token {
		t.Error("two sign-ins returned the same session")
	}
}

func TestLoginRefusesAWrongPassword(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	for _, wrong := range []string{
		otherPassword, goodPassword + " ", " " + goodPassword, strings.ToUpper(goodPassword), goodPassword[:len(goodPassword)-1],
		adminToken, mcpToken, "x", strings.Repeat("a", 5000),
	} {
		h.clock.Advance(lockCap) // keep the throttle out of this
		rep := h.login(wrong)
		if rep.code != http.StatusUnauthorized {
			t.Errorf("password %.20q: status = %d, want 401", wrong, rep.code)
			continue
		}
		if got := rep.header.Get("WWW-Authenticate"); got != "" {
			t.Errorf("a wrong password is answered with a challenge: %q", got)
		}
		if strings.Contains(rep.body, "token") || rep.errorMessage(t) != "incorrect password" {
			t.Errorf("body = %s", rep.body)
		}
	}
}

func TestLoginNeedsAPassword(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	for _, body := range []string{`{}`, `{"password": ""}`, `{"password": null}`} {
		if rep := h.do(http.MethodPost, loginPath, body); rep.code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", body, rep.code)
		}
	}
	// A request that is no attempt does not count against the client.
	for range 2 * freeFailures {
		h.do(http.MethodPost, loginPath, `{}`)
	}
	if rep := h.login(goodPassword); rep.code != http.StatusOK {
		t.Fatalf("login = %d, want 200", rep.code)
	}
}

func TestLoginBeforeSetupSaysSo(t *testing.T) {
	h := newHarness(t, "")
	rep := h.login(goodPassword)
	if rep.code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", rep.code, rep.body)
	}
	if !h.guard.SetupOpen() {
		t.Error("a login closed setup")
	}
}

func TestLoginWithTheAdminToken(t *testing.T) {
	t.Run("alone", func(t *testing.T) {
		h := newHarness(t, adminToken)
		if rep := h.login(adminToken); rep.code != http.StatusOK || !h.works(rep.token(t)) {
			t.Fatalf("login with the token = %d %s", rep.code, rep.body)
		}
		if rep := h.login("  " + adminToken + "\n"); rep.code != http.StatusOK {
			t.Errorf("login with the token and blanks around it = %d", rep.code)
		}
		if rep := h.login(goodPassword); rep.code != http.StatusUnauthorized {
			t.Errorf("login with another value = %d, want 401", rep.code)
		}
	})
	t.Run("beside a password", func(t *testing.T) {
		dir := t.TempDir()
		writeHash(t, dir, goodPassword)
		h := newHarnessIn(t, dir, adminToken)
		for _, secret := range []string{adminToken, goodPassword} {
			if rep := h.login(secret); rep.code != http.StatusOK || !h.works(rep.token(t)) {
				t.Errorf("login = %d %s", rep.code, rep.body)
			}
		}
		if rep := h.login(otherPassword); rep.code != http.StatusUnauthorized {
			t.Errorf("login with another value = %d, want 401", rep.code)
		}
	})
	t.Run("not configured", func(t *testing.T) {
		h := newHarness(t, "")
		h.mustSetup(goodPassword)
		if rep := h.login(adminToken); rep.code != http.StatusUnauthorized {
			t.Errorf("login with a token nobody configured = %d, want 401", rep.code)
		}
	})
}

// A password file that cannot be used is a fault of the server, not a wrong
// password: it is answered with a plain 500, not counted against the client, and
// never opens setup.
func TestLoginWithAnUnusableFile(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, dir string){
		"a directory":   func(t *testing.T, dir string) { putPasswordDir(t, dir) },
		"garbage":       func(t *testing.T, dir string) { putPasswordFile(t, dir, "garbage\n") },
		"an empty file": func(t *testing.T, dir string) { putPasswordFile(t, dir, "") },
		"two lines":     func(t *testing.T, dir string) { putPasswordFile(t, dir, "$argon2id$v=19\nsecond\n") },
		"another algorithm": func(t *testing.T, dir string) {
			putPasswordFile(t, dir, "$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234\n")
		},
		"a file too large": func(t *testing.T, dir string) { putPasswordFile(t, dir, strings.Repeat("a", maxFileBytes+1)) },
	} {
		dir := t.TempDir()
		prepare(t, dir)
		h := newHarnessIn(t, dir, "")
		for range 3 * freeFailures {
			rep := h.login(goodPassword)
			if rep.code != http.StatusInternalServerError {
				t.Fatalf("%s: status = %d %s, want 500", name, rep.code, rep.body)
			}
			if strings.Contains(rep.body, dir) || strings.Contains(rep.body, PasswordFileName) {
				t.Fatalf("%s: the answer names the path: %s", name, rep.body)
			}
		}
		if !strings.Contains(h.logs.String(), PasswordFileName) {
			t.Errorf("%s: the log does not say what is wrong: %q", name, h.logs.String())
		}
		if h.guard.SetupOpen() {
			t.Errorf("%s: setup is open", name)
		}
		if rep := h.do(http.MethodPost, setupPath, pw(goodPassword)); rep.code != http.StatusConflict {
			t.Errorf("%s: setup = %d, want 409", name, rep.code)
		}
	}
}

// With ADMIN_TOKEN the server can still be signed in to while the file is
// broken, as long as the file can be read at all: it is the token that proves
// who is asking.
func TestAdminTokenSignsInBesideADamagedFile(t *testing.T) {
	dir := t.TempDir()
	putPasswordFile(t, dir, "garbage\n")
	h := newHarnessIn(t, dir, adminToken)
	rep := h.login(adminToken)
	if rep.code != http.StatusOK || !h.works(rep.token(t)) {
		t.Fatalf("login = %d %s", rep.code, rep.body)
	}

	dir = t.TempDir()
	putPasswordDir(t, dir)
	h = newHarnessIn(t, dir, adminToken)
	if rep := h.login(adminToken); rep.code != http.StatusInternalServerError {
		t.Fatalf("with a directory in the way: login = %d, want 500", rep.code)
	}
	if !h.works(adminToken) {
		t.Fatal("the token itself stopped working")
	}
}

func TestLoginSlowsDownWrongPasswords(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	logged := h.logs.String()
	for i := 1; i <= freeFailures+1; i++ {
		if rep := h.login(fmt.Sprintf("wrong password %d", i)); rep.code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rep.code)
		}
		if i <= freeFailures && h.logs.String() != logged {
			t.Fatalf("attempt %d wrote to the log: %q", i, h.logs.String())
		}
	}
	if !strings.Contains(h.logs.String(), "locked") {
		t.Errorf("the log does not say the client is locked: %q", h.logs.String())
	}
	// Locked now, and the right password does not help until the time is up.
	rep := h.login(goodPassword)
	if rep.code != http.StatusTooManyRequests {
		t.Fatalf("status = %d %s, want 429", rep.code, rep.body)
	}
	if got := rep.header.Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
	if got := rep.fields(t)["retry_after"]; got != float64(1) {
		t.Errorf("retry_after = %v, want 1", got)
	}
	if rep.errorMessage(t) == "" || strings.Contains(rep.body, "token") {
		t.Errorf("body = %s", rep.body)
	}
	h.clock.Advance(500 * time.Millisecond)
	rep = h.login(goodPassword)
	if rep.code != http.StatusTooManyRequests || rep.header.Get("Retry-After") != "1" {
		t.Fatalf("half a second later: status = %d, Retry-After = %q; a fraction of a second rounds up", rep.code, rep.header.Get("Retry-After"))
	}
	h.clock.Advance(500 * time.Millisecond)
	if rep := h.login(goodPassword); rep.code != http.StatusOK {
		t.Fatalf("after the lock: status = %d, want 200", rep.code)
	}
	// The five free attempts are back after a sign-in.
	for i := range freeFailures {
		if rep := h.login(fmt.Sprintf("wrong again %d", i)); rep.code != http.StatusUnauthorized {
			t.Fatalf("attempt %d after a sign-in: status = %d, want 401", i, rep.code)
		}
	}
	if rep := h.login(goodPassword); rep.code != http.StatusOK {
		t.Fatalf("the fifth wrong attempt locked the client: %d", rep.code)
	}
}

func TestALockDoublesAndIsNotExtendedByRequestsDuringIt(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	for range freeFailures + 1 {
		h.login("wrong password")
	}
	for range 30 {
		if rep := h.login("wrong password"); rep.code != http.StatusTooManyRequests || rep.fields(t)["retry_after"] != float64(1) {
			t.Fatalf("during the lock: %d %s", rep.code, rep.body)
		}
	}
	h.clock.Advance(time.Second)
	if rep := h.login("wrong password"); rep.code != http.StatusUnauthorized {
		t.Fatalf("after the lock: status = %d, want 401", rep.code)
	}
	// The knocking during the lock did not count: this is the seventh failure,
	// and its lock is two seconds.
	if rep := h.login("wrong password"); rep.code != http.StatusTooManyRequests || rep.fields(t)["retry_after"] != float64(2) {
		t.Fatalf("the second lock: %d %s, want 2 seconds", rep.code, rep.body)
	}
	for _, want := range []string{
		"Warning: admin sign-ins from 192.0.2.1 are locked for 1s after repeated failed attempts",
		"Warning: admin sign-ins from 192.0.2.1 are locked for 2s after repeated failed attempts",
	} {
		if !strings.Contains(h.logs.String(), want) {
			t.Errorf("the log lacks %q: %q", want, h.logs.String())
		}
	}
	// One line for each lock, and none for the requests the lock turned away.
	if got := strings.Count(h.logs.String(), "locked for"); got != 2 {
		t.Errorf("the log has %d lock lines, want 2: %q", got, h.logs.String())
	}
}

// One address cannot lock another out, and a header cannot make one address
// look like another.
func TestTheLockBelongsToTheAddress(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	attacker := from("198.51.100.7:4321")
	for i := range 3 * freeFailures {
		h.login("wrong password", attacker, header("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", i)))
	}
	if rep := h.login(goodPassword, attacker, header("X-Forwarded-For", "203.0.113.200")); rep.code != http.StatusTooManyRequests {
		t.Fatalf("the attacker is not locked: %d", rep.code)
	}
	// The owner, from elsewhere, is untouched, even when the header names the
	// attacker.
	if rep := h.login(goodPassword, header("X-Forwarded-For", "198.51.100.7")); rep.code != http.StatusOK {
		t.Fatalf("the owner is locked out: %d", rep.code)
	}
	// The owner's own mistakes are counted for the owner. They do not make room
	// by pushing the attacker's lock out.
	if rep := h.login("a typo", header("X-Forwarded-For", "198.51.100.7")); rep.code != http.StatusUnauthorized {
		t.Fatalf("the owner's wrong password = %d, want 401", rep.code)
	}
	if rep := h.login(goodPassword, attacker); rep.code != http.StatusTooManyRequests {
		t.Fatalf("another client's mistake released the attacker: %d", rep.code)
	}
	// Another port is the same client.
	if rep := h.login(goodPassword, from("198.51.100.7:9999")); rep.code != http.StatusTooManyRequests {
		t.Fatalf("a new port gave the attacker a new client: %d", rep.code)
	}
}

// The lock holds for the admin token too: login is not a way to guess it
// without limit.
func TestTheLockAppliesToAdminTokenGuesses(t *testing.T) {
	h := newHarness(t, adminToken)
	for range freeFailures + 1 {
		h.login("a wrong guess at the token")
	}
	if rep := h.login(adminToken); rep.code != http.StatusTooManyRequests {
		t.Fatalf("login with the right token while locked = %d, want 429", rep.code)
	}
	h.clock.Advance(lockCap)
	if rep := h.login(adminToken); rep.code != http.StatusOK {
		t.Fatalf("login after the lock = %d, want 200", rep.code)
	}
}

// Requests that were already waiting for a derivation when the lock began are
// refused too, not checked one after another.
func TestTheLockIsCheckedAgainAfterWaiting(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	key := clientKey("192.0.2.1:1234")
	for range freeFailures {
		h.guard.throttle.fail(key)
	}
	release := holdSlot(t, h.guard)
	const waiting = 3
	codes := make(chan int, waiting)
	for range waiting {
		go func() { codes <- h.login("wrong password").code }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.guard.kdf.queued() < waiting {
		if time.Now().After(deadline) {
			release()
			t.Fatalf("only %d requests are waiting", h.guard.kdf.queued())
		}
		time.Sleep(time.Millisecond)
	}
	h.guard.throttle.fail(key) // the lock begins while they wait
	release()
	for range waiting {
		if code := <-codes; code != http.StatusTooManyRequests {
			t.Errorf("a waiting request answered %d, want 429", code)
		}
	}
}

// A request that is turned away for want of a derivation was no attempt at a
// password.
func TestAnswersOfBusyDoNotCountAsWrongPasswords(t *testing.T) {
	h := newHarness(t, "")
	h.mustSetup(goodPassword)
	release := fillSlot(t, h.guard)
	for range 4 * freeFailures {
		rep := h.login("wrong password")
		if rep.code != http.StatusServiceUnavailable || rep.header.Get("Retry-After") != "1" {
			release()
			t.Fatalf("status = %d, Retry-After = %q, want 503 and 1", rep.code, rep.header.Get("Retry-After"))
		}
	}
	// The admin token needs no derivation.
	release()
	for i := range freeFailures {
		if rep := h.login(fmt.Sprintf("wrong password %d", i)); rep.code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d; the busy answers were counted", i, rep.code)
		}
	}
}

func TestAdminTokenSignsInWhileBusy(t *testing.T) {
	dir := t.TempDir()
	writeHash(t, dir, goodPassword)
	h := newHarnessIn(t, dir, adminToken)
	defer fillSlot(t, h.guard)()
	if rep := h.login(adminToken); rep.code != http.StatusOK {
		t.Fatalf("login with the token = %d, want 200", rep.code)
	}
	if rep := h.login(goodPassword); rep.code != http.StatusServiceUnavailable {
		t.Fatalf("login with the password = %d, want 503", rep.code)
	}
}

func TestChangePassword(t *testing.T) {
	h := newHarness(t, "")
	first := h.mustSetup(goodPassword)
	second := h.mustLogin(goodPassword)
	before, err := os.ReadFile(h.passwordFile())
	if err != nil {
		t.Fatal(err)
	}

	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(first))
	if rep.code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rep.code, rep.body)
	}
	fresh := rep.token(t)
	if got, want := rep.text(t, "expires_at"), h.clock.Now().Add(sessionTTL).UTC().Format(time.RFC3339); got != want {
		t.Errorf("expires_at = %q, want %q", got, want)
	}
	if h.works(first) || h.works(second) {
		t.Error("a session survived the change")
	}
	if got := h.guard.sessions.size(); got != 1 {
		t.Errorf("%d sessions are held after the change, want only the new one", got)
	}
	if !h.works(fresh) {
		t.Error("the session the change returns does not work")
	}
	if rep := h.login(goodPassword); rep.code != http.StatusUnauthorized {
		t.Errorf("the old password signs in: %d", rep.code)
	}
	if rep := h.login(otherPassword); rep.code != http.StatusOK {
		t.Errorf("the new password does not sign in: %d", rep.code)
	}
	after, err := os.ReadFile(h.passwordFile())
	if err != nil || string(after) == string(before) || strings.Contains(string(after), otherPassword) {
		t.Errorf("the file after the change: %q, %v", after, err)
	}
	entries, err := os.ReadDir(h.dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("the directory holds %v after the change, want only the password file (%v)", entries, err)
	}
	if !strings.Contains(h.logs.String(), "changed") {
		t.Errorf("the log does not mention the change: %q", h.logs.String())
	}
}

func TestChangePasswordNeedsTheCurrentOne(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	before, _ := os.ReadFile(h.passwordFile())
	rep := h.do(http.MethodPost, passwordPath, change(otherPassword, "a third password"), bearer(session))
	// 403, never 401: a client treats a 401 as an expired session.
	if rep.code != http.StatusForbidden {
		t.Fatalf("status = %d %s, want 403", rep.code, rep.body)
	}
	if got := rep.header.Get("WWW-Authenticate"); got != "" {
		t.Errorf("the refusal carries a challenge: %q", got)
	}
	after, _ := os.ReadFile(h.passwordFile())
	if string(before) != string(after) {
		t.Error("the file changed")
	}
	if !h.works(session) {
		t.Error("a wrong current password ended the session")
	}
}

func TestChangePasswordRules(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"a short new password": {change(goodPassword, "only nine"), 400},
		"a long new password":  {change(goodPassword, strings.Repeat("a", MaxPasswordLength+1)), 400},
		"no new password":      {`{"current": "` + goodPassword + `"}`, 400},
		"no current password":  {`{"new": "` + otherPassword + `"}`, 400},
		"the MCP token":        {change(goodPassword, mcpToken), 400},
	} {
		h := newHarness(t, "", WithMCPToken(mcpToken))
		session := h.mustSetup(goodPassword)
		// Refused before a derivation, so also while every derivation is refused.
		release := fillSlot(t, h.guard)
		rep := h.do(http.MethodPost, passwordPath, tc.body, bearer(session))
		release()
		if rep.code != tc.code {
			t.Errorf("%s: status = %d %s, want %d", name, rep.code, rep.body, tc.code)
		}
		if !h.works(session) {
			t.Errorf("%s: the refusal ended the session", name)
		}
	}
}

func TestChangePasswordBeforeThereIsOne(t *testing.T) {
	h := newHarness(t, adminToken)
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(adminToken))
	if rep.code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", rep.code, rep.body)
	}
	if _, err := os.Stat(h.passwordFile()); err == nil {
		t.Fatal("the change created a password file")
	}
}

func TestChangePasswordWithAnUnusableFile(t *testing.T) {
	dir := t.TempDir()
	putPasswordDir(t, dir)
	h := newHarnessIn(t, dir, adminToken)
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(adminToken))
	if rep.code != http.StatusInternalServerError {
		t.Fatalf("status = %d %s, want 500", rep.code, rep.body)
	}
	if strings.Contains(rep.body, dir) {
		t.Errorf("the answer names the path: %s", rep.body)
	}
}

// Wrong current passwords are counted with the wrong passwords of sign-in, from
// the same address.
func TestChangePasswordIsThrottledWithLogin(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	for range freeFailures - 2 {
		h.login("wrong password")
	}
	for range 2 {
		if rep := h.do(http.MethodPost, passwordPath, change("wrong password", otherPassword), bearer(session)); rep.code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rep.code)
		}
	}
	// The sixth wrong attempt of the five free ones across both routes.
	if rep := h.do(http.MethodPost, passwordPath, change("wrong password", otherPassword), bearer(session)); rep.code != http.StatusForbidden {
		t.Fatalf("the sixth attempt: status = %d, want 403", rep.code)
	}
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	if rep.code != http.StatusTooManyRequests || rep.header.Get("Retry-After") != "1" {
		t.Fatalf("status = %d, Retry-After = %q; want a lock", rep.code, rep.header.Get("Retry-After"))
	}
	if rep := h.login(goodPassword); rep.code != http.StatusTooManyRequests {
		t.Fatalf("login is not locked with the change: %d", rep.code)
	}
	h.clock.Advance(time.Second)
	if rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session)); rep.code != http.StatusOK {
		t.Fatalf("after the lock: status = %d, want 200", rep.code)
	}
}

func TestChangePasswordWhileBusy(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	release := fillSlot(t, h.guard)
	defer release()
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	if rep.code != http.StatusServiceUnavailable || rep.header.Get("Retry-After") != "1" {
		t.Fatalf("status = %d, Retry-After = %q, want 503 and 1", rep.code, rep.header.Get("Retry-After"))
	}
	if !h.works(session) {
		t.Error("a refused change ended the session")
	}
}

// The password is checked against the file as it was read, and the new one
// replaces exactly that file. A change made by someone else while the request
// waited for its turn is not overwritten.
func TestChangePasswordDoesNotOverwriteAConcurrentChange(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	release := holdSlot(t, h.guard)
	done := make(chan reply, 1)
	go func() {
		done <- h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	}()
	deadline := time.Now().Add(5 * time.Second)
	for h.guard.kdf.queued() < 1 {
		if time.Now().After(deadline) {
			release()
			t.Fatal("the request never started waiting")
		}
		time.Sleep(time.Millisecond)
	}
	// Another process resets the password in the meantime.
	writeHash(t, h.dir, "set by the command line")
	release()
	rep := <-done
	if rep.code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", rep.code, rep.body)
	}
	if ok, err := verifyPassword(readHash(t, h.dir), "set by the command line"); !ok || err != nil {
		t.Fatalf("the concurrent change was overwritten: %v, %v", ok, err)
	}
	if strings.Contains(rep.body, "token") {
		t.Errorf("the refusal carries a session: %s", rep.body)
	}
}

func readHash(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(h2path(dir))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestSessionAfterAChangeOfPasswordByAdminTokenSession(t *testing.T) {
	dir := t.TempDir()
	writeHash(t, dir, goodPassword)
	h := newHarnessIn(t, dir, adminToken)
	session := h.mustLogin(adminToken)
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	if rep.code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rep.code, rep.body)
	}
	if h.works(session) {
		t.Error("the session survived the change")
	}
	if !h.works(rep.token(t)) || !h.works(adminToken) {
		t.Error("the new session or the token does not work")
	}
	// The token is no substitute for the current password.
	if rep := h.do(http.MethodPost, passwordPath, change(adminToken, goodPassword), bearer(adminToken)); rep.code != http.StatusForbidden {
		t.Errorf("the token as the current password: status = %d, want 403", rep.code)
	}
}

func TestLogsHoldNoSecrets(t *testing.T) {
	h := newHarness(t, adminToken, WithMCPToken(mcpToken))
	sessions := []string{h.mustLogin(adminToken)}
	h.do(http.MethodPost, setupPath, pw(goodPassword)) // refused: ADMIN_TOKEN is set
	writeHash(t, h.dir, goodPassword)
	for range freeFailures + 2 {
		h.login("wrong password " + otherPassword)
	}
	h.clock.Advance(lockCap)
	sessions = append(sessions, h.mustLogin(goodPassword))
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(sessions[1]))
	sessions = append(sessions, rep.token(t))
	h.do(http.MethodPost, logoutPath, "", bearer(sessions[2]))
	h.do(http.MethodPost, setupPath, pw(goodPassword), host("evil.example"))

	logs := h.logs.String()
	if logs == "" {
		t.Fatal("nothing was logged")
	}
	for _, secret := range append([]string{adminToken, mcpToken, goodPassword, otherPassword, "wrong password"}, sessions...) {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds a secret: %q", secret)
		}
	}
}

// A client that is locked is answered before anything else is spent on it,
// even when no password could be checked at the moment.
func TestALockedClientCostsNoHash(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	for range freeFailures + 1 {
		h.login("a wrong password")
	}
	defer fillSlot(t, h.guard)()
	if rep := h.login(goodPassword); rep.code != http.StatusTooManyRequests {
		t.Errorf("login: status = %d, want 429 and not 503", rep.code)
	}
	if rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session)); rep.code != http.StatusTooManyRequests {
		t.Errorf("change: status = %d, want 429 and not 503", rep.code)
	}
}

// The token needs no hash, so signing in with it does not wait for one; and a
// token that was right clears what wrong guesses had counted.
func TestSigningInWithTheAdminTokenClearsTheFailures(t *testing.T) {
	h := newHarness(t, adminToken)
	for range freeFailures {
		h.login("a wrong guess at the token")
	}
	h.mustLogin(adminToken)
	for i := range freeFailures {
		if rep := h.login("a wrong guess at the token"); rep.code != http.StatusUnauthorized {
			t.Fatalf("guess %d after the sign-in: status = %d, want 401; the sign-in did not clear the failures", i+1, rep.code)
		}
	}
}

// A session issued while there was no password file belongs to that absence.
// Once the path holds something that cannot be read there is nothing it can be
// compared with, and it ends.
func TestNoSessionSurvivesAnUnreadablePasswordFile(t *testing.T) {
	h := newHarness(t, adminToken)
	session := h.mustLogin(adminToken)
	if !h.works(session) {
		t.Fatal("the session does not work before the change")
	}
	putPasswordDir(t, h.dir)
	if h.works(session) {
		t.Fatal("the session survived a directory taking the place of the password file")
	}
	if !h.works(adminToken) {
		t.Fatal("the admin token stopped working")
	}
}

func TestRemoteHost(t *testing.T) {
	for remote, want := range map[string]string{
		"192.0.2.1:1234":    "192.0.2.1",
		"[2001:db8::1]:443": "2001:db8::1",
		"192.0.2.1":         "192.0.2.1",
		"@":                 "@",
		"":                  "",
	} {
		if got := remoteHost(&http.Request{RemoteAddr: remote}); got != want {
			t.Errorf("remoteHost(%q) = %q, want %q", remote, got, want)
		}
	}
}

// The body limit is 8 KiB: a body of exactly that is read, one byte more is
// refused.
func TestTheBodyLimitIsEightKiB(t *testing.T) {
	valid := pw(goodPassword)
	for _, tc := range []struct{ size, code int }{
		{8192, http.StatusCreated},
		{8193, http.StatusRequestEntityTooLarge},
	} {
		h := newHarness(t, "")
		// Blanks after the object are still one JSON value.
		body := valid + strings.Repeat(" ", tc.size-len(valid))
		if rep := h.do(http.MethodPost, setupPath, body); rep.code != tc.code {
			t.Errorf("a body of %d bytes: status = %d %s, want %d", tc.size, rep.code, rep.body, tc.code)
		}
	}
}

// What a client sends as its Host goes to the log in part and on one line, so
// that a request cannot flood the log or forge lines in it.
func TestARefusedHostIsLoggedInPartAndOnOneLine(t *testing.T) {
	h := newHarness(t, "")
	for _, name := range []string{strings.Repeat("a", 5000) + ".example", "evil.example\nWarning: a forged line"} {
		before := h.logs.String()
		if rep := h.do(http.MethodPost, setupPath, pw(goodPassword), host(name)); rep.code != http.StatusForbidden {
			t.Fatalf("Host %.20q: status = %d, want 403", name, rep.code)
		}
		line := strings.TrimPrefix(h.logs.String(), before)
		if len(line) > 600 || strings.Count(line, "\n") != 1 {
			t.Errorf("Host %.20q: the log gained %d bytes in %d lines: %.300q", name, len(line), strings.Count(line, "\n"), line)
		}
	}
}

// Every key derivation runs while it holds the slot. That is what bounds the
// memory that a burst of requests can take.
func TestEveryDerivationHoldsTheSlot(t *testing.T) {
	h := newHarness(t, "")
	var mu sync.Mutex
	var held []int
	original := idKey
	idKey = func(password, salt []byte, passes, memory uint32, threads uint8, keyLen uint32) []byte {
		mu.Lock()
		held = append(held, len(h.guard.kdf.running))
		mu.Unlock()
		return original(password, salt, passes, memory, threads, keyLen)
	}
	t.Cleanup(func() { idKey = original })

	session := h.mustSetup(goodPassword)
	h.login("a wrong password")
	h.mustLogin(goodPassword)
	h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))

	// Setup hashes once, each sign-in derives once, and a change derives twice:
	// to check the current password and to hash the new one.
	if len(held) != 5 {
		t.Fatalf("%d derivations, want 5", len(held))
	}
	for i, n := range held {
		if n != 1 {
			t.Errorf("derivation %d ran with %d in the slot, want 1", i+1, n)
		}
	}
}

// A password that cannot be hashed is the server's failure: 500, and the reason
// in the log only.
func TestAPasswordThatCannotBeHashedIsAServerError(t *testing.T) {
	// A cost out of range, which argon2 itself would panic on.
	unhashable := withCost(cost{})

	t.Run("setup", func(t *testing.T) {
		h := newHarness(t, "", unhashable)
		rep := h.do(http.MethodPost, setupPath, pw(goodPassword))
		if rep.code != http.StatusInternalServerError || rep.errorMessage(t) != msgSave {
			t.Fatalf("status = %d %s, want 500 and %q", rep.code, rep.body, msgSave)
		}
		if !h.guard.SetupOpen() {
			t.Error("a failed setup closed setup")
		}
		if !strings.Contains(h.logs.String(), "Warning:") {
			t.Errorf("the log does not say what failed: %q", h.logs.String())
		}
	})
	t.Run("change", func(t *testing.T) {
		dir := t.TempDir()
		writeHash(t, dir, goodPassword)
		h := newHarnessIn(t, dir, "", unhashable)
		session := h.mustLogin(goodPassword)
		before := readHash(t, dir)
		rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
		if rep.code != http.StatusInternalServerError || rep.errorMessage(t) != msgSave {
			t.Fatalf("status = %d %s, want 500 and %q", rep.code, rep.body, msgSave)
		}
		if readHash(t, dir) != before {
			t.Error("the file changed")
		}
		if !h.works(session) {
			t.Error("a failed change ended the session")
		}
		if !strings.Contains(h.logs.String(), "Warning:") {
			t.Errorf("the log does not say what failed: %q", h.logs.String())
		}
	})
}

// A change with the right current password is a success like a sign-in, and
// clears the wrong attempts that came before it.
func TestChangingThePasswordClearsTheFailures(t *testing.T) {
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	wrong := func(session string) {
		t.Helper()
		for i := range freeFailures {
			rep := h.do(http.MethodPost, passwordPath, change("a wrong password", "a third password!"), bearer(session))
			if rep.code != http.StatusForbidden {
				t.Fatalf("wrong attempt %d: status = %d %s, want 403", i+1, rep.code, rep.body)
			}
		}
	}
	wrong(session)
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	if rep.code != http.StatusOK {
		t.Fatalf("the change: status = %d %s, want 200", rep.code, rep.body)
	}
	// Five more are free: the change cleared the five before it.
	wrong(rep.token(t))
}

// A file that holds something other than a hash is the server's problem, not a
// wrong password: 500, with the file named in the log only.
func TestChangePasswordWithADamagedHash(t *testing.T) {
	dir := t.TempDir()
	putPasswordFile(t, dir, "this is not a hash\n")
	h := newHarnessIn(t, dir, adminToken)
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(adminToken))
	if rep.code != http.StatusInternalServerError || rep.errorMessage(t) != msgFault {
		t.Fatalf("status = %d %s, want 500 and %q", rep.code, rep.body, msgFault)
	}
	if strings.Contains(rep.body, dir) || strings.Contains(rep.body, PasswordFileName) {
		t.Errorf("the answer names the file: %s", rep.body)
	}
	if !strings.Contains(h.logs.String(), PasswordFileName) {
		t.Errorf("the log does not name the file: %q", h.logs.String())
	}
}

// A new password that cannot be written leaves the old one and the session
// alone.
func TestAChangeThatCannotBeSavedIsAServerError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	h := newHarness(t, "")
	session := h.mustSetup(goodPassword)
	before := readHash(t, h.dir)
	// The file can be read, but nothing can be created next to it.
	if err := os.Chmod(h.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.dir, 0o700) })
	rep := h.do(http.MethodPost, passwordPath, change(goodPassword, otherPassword), bearer(session))
	if rep.code != http.StatusInternalServerError || rep.errorMessage(t) != msgSave {
		t.Fatalf("status = %d %s, want 500 and %q", rep.code, rep.body, msgSave)
	}
	if strings.Contains(rep.body, h.dir) {
		t.Errorf("the answer names the directory: %s", rep.body)
	}
	_ = os.Chmod(h.dir, 0o700)
	if readHash(t, h.dir) != before {
		t.Error("the file changed")
	}
	if !h.works(session) {
		t.Error("a failed change ended the session")
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }
func (failingBody) Close() error             { return nil }

// A body that breaks off is a bad request, said the same way as one that is not
// JSON.
func TestABodyThatCannotBeReadIsABadRequest(t *testing.T) {
	h := newHarness(t, "")
	rep := h.do(http.MethodPost, setupPath, "", func(r *http.Request) { r.Body = failingBody{} })
	if rep.code != http.StatusBadRequest || rep.errorMessage(t) != "invalid JSON body" {
		t.Fatalf("status = %d %s, want 400 and the fixed message", rep.code, rep.body)
	}
	if !h.guard.SetupOpen() {
		t.Error("a broken request closed setup")
	}
}
