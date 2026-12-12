package instances

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
)

type connectionPayload struct {
	DSN       string `json:"dsn"`
	HasSecret bool   `json:"has_secret"`
}

func getConnection(t *testing.T, m *Manager, path string) connectionPayload {
	t.Helper()
	rec := request(t, m, http.MethodGet, path, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
	}
	var view connectionPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, rec.Body.String())
	}
	return view
}

func TestShowConnectionWithoutItsSecrets(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://admin:SECRET-PW@db.example:5433/app?sslmode=require&sslpassword=SECRET-KEY&application_name=x")

	rec := request(t, m, http.MethodGet, "/api/instances/alpha/connection", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	checkNoSecret(t, "connection", rec.Body.String(), "SECRET-PW")
	checkNoSecret(t, "connection", rec.Body.String(), "SECRET-KEY")
	var view connectionPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	want := connectionPayload{DSN: "postgres://admin@db.example:5433/app?sslmode=require&application_name=x", HasSecret: true}
	if view != want {
		t.Errorf("connection = %+v, want %+v", view, want)
	}

	// The ID is matched as on the other item routes.
	if got := getConnection(t, m, "/api/instances/ALPHA/connection/"); got != want {
		t.Errorf("connection by another spelling = %+v, want %+v", got, want)
	}
}

func TestShowConnectionOmitsDriverCredentials(t *testing.T) {
	m, _ := openTestManager(t)
	for _, tc := range []struct{ id, shown, param string }{
		{"pg", "postgres://alice@db/app?sslmode=require", "password+=hidden"},
		{"sql", "sqlserver://alice@db:1433?database=app", "Change%20Password=hidden"},
	} {
		mustCreate(t, m, tc.id, tc.shown+"&"+tc.param)
		if got := getConnection(t, m, "/api/instances/"+tc.id+"/connection"); !got.HasSecret || got.DSN != tc.shown {
			t.Errorf("%s: connection view did not remove a driver credential", tc.id)
		}
	}
}

func TestShowConnectionWithoutSecrets(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "plain", "mysql://root@db:3306/app?charset=utf8mb4")
	file := sqliteFixture(t)
	mustCreate(t, m, "file", file)

	for path, want := range map[string]connectionPayload{
		"/api/instances/plain/connection": {DSN: "mysql://root@db:3306/app?charset=utf8mb4"},
		"/api/instances/file/connection":  {DSN: file},
	} {
		if got := getConnection(t, m, path); got != want {
			t.Errorf("GET %s = %+v, want %+v", path, got, want)
		}
	}
}

func TestShowConnectionErrors(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://u:SECRET-PW@h/db")
	// Accepted when it was stored, but its query cannot be split for sure.
	mustCreate(t, m, "odd", "postgres://u:SECRET-PW@h/db?a=1;password=SECRET-PW")

	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/instances/nobody/connection", http.StatusNotFound},
		{http.MethodGet, "/api/instances/Not%21Valid/connection", http.StatusNotFound},
		{http.MethodPost, "/api/instances/alpha/connection", http.StatusMethodNotAllowed},
		{http.MethodPatch, "/api/instances/alpha/connection", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/instances/alpha/connection", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/instances/odd/connection", http.StatusUnprocessableEntity},
		{http.MethodGet, "/api/instances/a/b/connection", http.StatusNotFound},
	} {
		rec := request(t, m, tc.method, tc.path, "", nil)
		assertJSONError(t, rec, tc.want)
		checkNoSecret(t, tc.method+" "+tc.path, rec.Body.String(), "SECRET-PW")
		if tc.want == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodGet {
			t.Errorf("%s %s: Allow = %q, want GET", tc.method, tc.path, rec.Header().Get("Allow"))
		}
	}
}

// An instance may be called "connection"; its own routes keep working.
func TestAnInstanceCalledConnection(t *testing.T) {
	m, _ := openTestManager(t)
	file := sqliteFixture(t)
	mustCreate(t, m, "connection", file)

	if code, body := call(t, m, http.MethodGet, "/api/instances/connection", ""); code != http.StatusOK {
		t.Errorf("GET item = %d %s", code, body)
	}
	if code, body := call(t, m, http.MethodPost, "/api/instances/connection/test", `{}`); code != http.StatusOK {
		t.Errorf("POST test = %d %s", code, body)
	}
	if got := getConnection(t, m, "/api/instances/connection/connection"); got.DSN != file {
		t.Errorf("GET connection = %+v, want %q", got, file)
	}
	body := `{"dsn":` + strconv.Quote(file) + `}`
	if code, body := call(t, m, http.MethodPost, "/api/instances/connection/connection/test", body); code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Errorf("POST connection test = %d %s", code, body)
	}
}

// The connection of an instance from the environment is not the API's to show
// or to combine with an edit.
func TestExternalInstanceHasNoConnectionRoutes(t *testing.T) {
	m, _ := openTestManager(t)
	m.SetExternal([]config.DatabaseConfig{{ID: "alpha", Name: "external", DSN: "postgres://u:SECRET-PW@h/db"}})

	for _, spelling := range []string{"alpha", "ALPHA", "%20alpha", "alpha%20"} {
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/instances/" + spelling + "/connection", ""},
			{http.MethodPost, "/api/instances/" + spelling + "/connection/test", `{"dsn":"postgres://u@h/db"}`},
		} {
			rec := request(t, m, tc.method, tc.path, tc.body, nil)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d %s, want 403", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			checkNoSecret(t, tc.path, rec.Body.String(), "SECRET-PW")
		}
	}
}

// storedDSN reads what the store holds for id, which no route shows.
func storedDSN(t *testing.T, m *Manager, id string) string {
	t.Helper()
	rec, err := m.get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.DSN
}

func TestPatchKeepSecrets(t *testing.T) {
	const saved = "postgres://admin:SECRET-PW@db:5432/app?sslmode=require&sslpassword=SECRET-KEY"
	for _, tc := range []struct {
		name, body, want string
	}{
		{"without keep_secrets the dsn replaces the stored one", `{"dsn":"postgres://admin@db2:5432/app"}`, "postgres://admin@db2:5432/app"},
		{"keep_secrets false is the same", `{"dsn":"postgres://admin@db2:5432/app","keep_secrets":false}`, "postgres://admin@db2:5432/app"},
		{"a blank password keeps the saved one", `{"dsn":"postgres://admin@db2:6432/app?sslmode=require","keep_secrets":true}`, "postgres://admin:SECRET-PW@db2:6432/app?sslmode=require&sslpassword=SECRET-KEY"},
		{"a typed password wins", `{"dsn":"postgres://admin:NEW-PW@db:5432/app?sslmode=require","keep_secrets":true}`, "postgres://admin:NEW-PW@db:5432/app?sslmode=require&sslpassword=SECRET-KEY"},
		{"what the connection route showed comes back as it was", `{"dsn":"postgres://admin@db:5432/app?sslmode=require","keep_secrets":true}`, saved},
		{"keep_secrets without a dsn changes nothing", `{"keep_secrets":true}`, saved},
		{"keep_secrets with a blank dsn changes nothing", `{"dsn":"  ","keep_secrets":true}`, saved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := openTestManager(t)
			mustCreate(t, m, "alpha", saved)
			rec := request(t, m, http.MethodPatch, "/api/instances/alpha", tc.body, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			checkNoSecret(t, "patch", rec.Body.String(), "SECRET-PW")
			checkNoSecret(t, "patch", rec.Body.String(), "SECRET-KEY")
			if got := storedDSN(t, m, "alpha"); got != tc.want {
				t.Errorf("stored DSN = %q, want %q", got, tc.want)
			}
		})
	}
}

// The status of a connection belongs to the DSN that was tested: an edit that
// ends up with the same DSN keeps it, any other one resets it.
func TestPatchKeepSecretsComparesTheCompletedDSN(t *testing.T) {
	const saved = "postgres://admin:SECRET-PW@db:5432/app"
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", saved)
	if err := m.recordStatus(context.Background(), "alpha", saved, true, ""); err != nil {
		t.Fatal(err)
	}
	status := func() string {
		rec, err := m.get(context.Background(), "alpha")
		if err != nil {
			t.Fatal(err)
		}
		return rec.Status
	}

	call(t, m, http.MethodPatch, "/api/instances/alpha", `{"dsn":"postgres://admin@db:5432/app","keep_secrets":true}`)
	if got := status(); got != statusOK {
		t.Fatalf("status after an edit that changed nothing = %q, want %q", got, statusOK)
	}
	call(t, m, http.MethodPatch, "/api/instances/alpha", `{"dsn":"postgres://admin@db:5433/app","keep_secrets":true}`)
	if got := status(); got != statusUnknown {
		t.Fatalf("status after a new port = %q, want %q", got, statusUnknown)
	}
}

func TestAmbiguousEditDoesNotReplaceSavedPassword(t *testing.T) {
	m, _ := openTestManager(t)
	const stored = "postgres://user:saved@db/app"
	mustCreate(t, m, "alpha", stored)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/instances/alpha", `{"dsn":"postgres://user:one@db/app?pwd=two","keep_secrets":true}`},
		{http.MethodPost, "/api/instances/alpha/connection/test", `{"dsn":"postgres://user:one@db/app?pwd=two"}`},
	} {
		rec := request(t, m, tc.method, tc.path, tc.body, nil)
		assertJSONError(t, rec, http.StatusBadRequest)
		if !strings.Contains(rec.Body.String(), "one URL-encoded password") {
			t.Errorf("%s should explain how to give one password", tc.method)
		}
		if storedDSN(t, m, "alpha") != stored {
			t.Error("a refused edit replaced the saved password")
		}
	}
}

func TestPatchKeepSecretsRefusals(t *testing.T) {
	long := strings.Repeat("p", 4000)
	for _, tc := range []struct {
		name, saved, body string
	}{
		{"the completed dsn is too long", "postgres://u:" + long + "@h/db", fmt.Sprintf(`{"dsn":"postgres://u@h/db?application_name=%s","keep_secrets":true}`, strings.Repeat("a", 4300))},
		{"the saved dsn cannot be taken apart", "postgres://u:SECRET-PW@h/db?a=1;b=2", `{"dsn":"postgres://u@h/db","keep_secrets":true}`},
		{"the new dsn cannot be taken apart", "postgres://u:SECRET-PW@h/db", `{"dsn":"postgres://u@h/db?a=1;b=2","keep_secrets":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := openTestManager(t)
			mustCreate(t, m, "alpha", tc.saved)
			rec := request(t, m, http.MethodPatch, "/api/instances/alpha", tc.body, nil)
			assertJSONError(t, rec, http.StatusBadRequest)
			checkNoSecret(t, "patch", rec.Body.String(), "SECRET-PW")
			checkNoSecret(t, "patch", rec.Body.String(), long)
			if got := storedDSN(t, m, "alpha"); got != tc.saved {
				t.Errorf("a refused edit changed the stored DSN to %q", got)
			}
		})
	}

	// Without keep_secrets the same saved DSN is simply replaced.
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://u:SECRET-PW@h/db?a=1;b=2")
	if code, body := call(t, m, http.MethodPatch, "/api/instances/alpha", `{"dsn":"postgres://u:other@h/db"}`); code != http.StatusOK {
		t.Fatalf("replace = %d %s", code, body)
	}
}

// The saved secrets are read in the same transaction as the update, so an edit
// that races another one is completed from what the store holds when it lands.
func TestPatchKeepSecretsRacingOtherEdits(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://admin:SECRET-PW@db:5432/app")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			call(t, m, http.MethodPatch, "/api/instances/alpha", fmt.Sprintf(`{"dsn":"postgres://admin@db:%d/app","keep_secrets":true}`, 6000+i))
		}(i)
		go func(i int) {
			defer wg.Done()
			call(t, m, http.MethodPatch, "/api/instances/alpha", fmt.Sprintf(`{"name":"name-%d"}`, i))
		}(i)
	}
	wg.Wait()

	got := storedDSN(t, m, "alpha")
	if !strings.HasPrefix(got, "postgres://admin:SECRET-PW@db:60") {
		t.Fatalf("stored DSN after racing edits = %q, want the saved password kept", got)
	}
}

// draftResult is the answer to a connection test that records nothing.
type draftResult struct {
	OK        bool   `json:"ok"`
	LatencyMS *int64 `json:"latency_ms"`
	Error     string `json:"error"`
}

// draftTest posts draft to a test route that records nothing and checks that
// it answers like POST /api/connection/test: ok, latency_ms and error.
func draftTest(t *testing.T, m *Manager, path, draft string) (draftResult, string) {
	t.Helper()
	rec := request(t, m, http.MethodPost, path, `{"dsn":`+strconv.Quote(draft)+`}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatalf("POST %s: %v: %s", path, err, rec.Body.String())
	}
	for key := range fields {
		if key != "ok" && key != "latency_ms" && key != "error" {
			t.Errorf("POST %s answered with %q, which a preview test has not: %s", path, key, rec.Body.String())
		}
	}
	var result draftResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("POST %s: %v: %s", path, err, rec.Body.String())
	}
	if result.LatencyMS == nil {
		t.Errorf("POST %s answered without latency_ms: %s", path, rec.Body.String())
	}
	return result, rec.Body.String()
}

// fakePostgres is a PostgreSQL server that asks for a cleartext password and
// turns every login down with an error that repeats what the client sent: its
// startup parameters and its password.
type fakePostgres struct {
	addr   string
	logins chan map[string]string
}

func startFakePostgres(t *testing.T) *fakePostgres {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	pg := &fakePostgres{addr: ln.Addr().String(), logins: make(chan map[string]string, 8)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go pg.serve(conn)
		}
	}()
	return pg
}

// nextLogin returns what the next client that logged in sent.
func (pg *fakePostgres) nextLogin(t *testing.T) map[string]string {
	t.Helper()
	select {
	case login := <-pg.logins:
		return login
	case <-time.After(5 * time.Second):
		t.Fatal("nobody logged in to the fake PostgreSQL server")
		return nil
	}
}

func (pg *fakePostgres) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	login, err := readStartup(conn)
	if err != nil {
		return
	}
	// AuthenticationCleartextPassword.
	if _, err := conn.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 3}); err != nil {
		return
	}
	kind, body, err := readPGMessage(conn)
	if err != nil || kind != 'p' {
		return
	}
	login["password"] = strings.TrimSuffix(string(body), "\x00")
	pg.logins <- login

	keys := make([]string, 0, len(login))
	for key := range login {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	echo := "password authentication failed, got"
	for _, key := range keys {
		echo += fmt.Sprintf(" %s %q", key, login[key])
	}
	fields := "SFATAL\x00C28P01\x00M" + echo + "\x00\x00"
	reply := binary.BigEndian.AppendUint32([]byte{'E'}, uint32(4+len(fields)))
	_, _ = conn.Write(append(reply, fields...))
}

// readStartup reads the startup message of a client, turning down its requests
// for encryption first.
func readStartup(conn net.Conn) (map[string]string, error) {
	for {
		body, err := readPGFrame(conn)
		if err != nil {
			return nil, err
		}
		if len(body) < 4 {
			return nil, errors.New("short startup message")
		}
		switch binary.BigEndian.Uint32(body) {
		case 80877103, 80877104: // SSLRequest, GSSENCRequest
			if _, err := conn.Write([]byte{'N'}); err != nil {
				return nil, err
			}
			continue
		}
		login := map[string]string{}
		pairs := strings.Split(string(body[4:]), "\x00")
		for i := 0; i+1 < len(pairs) && pairs[i] != ""; i += 2 {
			login[pairs[i]] = pairs[i+1]
		}
		return login, nil
	}
}

func readPGMessage(r io.Reader) (byte, []byte, error) {
	var kind [1]byte
	if _, err := io.ReadFull(r, kind[:]); err != nil {
		return 0, nil, err
	}
	body, err := readPGFrame(r)
	return kind[0], body, err
}

func readPGFrame(r io.Reader) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n < 4 || n > 1<<16 {
		return nil, errors.New("bad message length")
	}
	body := make([]byte, n-4)
	_, err := io.ReadFull(r, body)
	return body, err
}

// An edit is tested as saving it would complete it, with the saved secrets it
// leaves out, and none of them comes back: not even from a server that repeats
// them in its error.
func TestDraftTestUsesTheSavedSecrets(t *testing.T) {
	pg := startFakePostgres(t)
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://admin:SECRET-PW@"+pg.addr+"/app?sslmode=disable&token=SECRET-TOKEN")
	const path = "/api/instances/alpha/connection/test"

	result, body := draftTest(t, m, path, "postgres://admin@"+pg.addr+"/app?sslmode=disable&application_name=draft")
	login := pg.nextLogin(t)
	for key, want := range map[string]string{"user": "admin", "database": "app", "application_name": "draft", "token": "SECRET-TOKEN", "password": "SECRET-PW"} {
		if login[key] != want {
			t.Errorf("the server got %s=%q, want %q", key, login[key], want)
		}
	}
	if result.OK || !strings.Contains(result.Error, "authentication failed") {
		t.Errorf("result = %+v, want the refusal of the server", result)
	}
	checkNoSecret(t, "draft test", body, "SECRET-PW")
	checkNoSecret(t, "draft test", body, "SECRET-TOKEN")

	// A password typed into the edit is the one sent.
	_, body = draftTest(t, m, path, "postgres://admin:NEW-PW@"+pg.addr+"/app?sslmode=disable")
	if login := pg.nextLogin(t); login["password"] != "NEW-PW" || login["token"] != "SECRET-TOKEN" {
		t.Errorf("the server got %v, want the typed password and the saved token", login)
	}
	checkNoSecret(t, "draft test", body, "NEW-PW")
	checkNoSecret(t, "draft test", body, "SECRET-TOKEN")
}

func TestEditResponseRedactsPreviouslyRecordedErrors(t *testing.T) {
	m, _ := openTestManager(t)
	const saved = "postgres://alice@db/app?token=stored-value"
	mustCreate(t, m, "alpha", saved)
	if err := m.recordStatus(context.Background(), "alpha", saved, false, "authentication failed: stored-value"); err != nil {
		t.Fatal(err)
	}
	code, body := call(t, m, http.MethodPatch, "/api/instances/alpha", `{"name":"renamed"}`)
	if code != http.StatusOK || !strings.Contains(body, "authentication failed") || strings.Contains(body, "stored-value") {
		t.Error("edit response should redact a credential in a previously recorded error")
	}
}

// Reopening an edited instance switches Test from the draft route to the
// saved-instance route. Neither the response nor status may reveal a value
// carried forward by the edit.
func TestRetestingAnEditKeepsCarriedCredentialsPrivate(t *testing.T) {
	pg := startFakePostgres(t)
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://admin@db/app?sslmode=disable&password+=saved-pw&token=saved-token")
	const path = "/api/instances/alpha"
	view := getConnection(t, m, path+"/connection")
	draft := strings.Replace(view.DSN, "@db/", "@"+pg.addr+"/", 1)
	if code, _ := call(t, m, http.MethodPatch, path, `{"dsn":`+strconv.Quote(draft)+`,"keep_secrets":true}`); code != http.StatusOK {
		t.Fatalf("edit failed with %d", code)
	}
	code, body := call(t, m, http.MethodPost, path+"/test", `{}`)
	if code != http.StatusOK || !strings.Contains(body, "authentication failed") {
		t.Fatal("expected the test server's error")
	}
	login := pg.nextLogin(t)
	_, status := call(t, m, http.MethodGet, path, "")
	record, err := m.get(context.Background(), "alpha")
	if err != nil || !strings.Contains(record.StatusError, "authentication failed") {
		t.Fatal("missing recorded status after a saved instance test")
	}
	for key, value := range map[string]string{"password": "saved-pw", "token": "saved-token"} {
		if login[key] != value {
			t.Errorf("%s was not carried over", key)
		}
		if strings.Contains(body, value) || strings.Contains(status, value) || strings.Contains(record.StatusError, value) {
			t.Errorf("%s appeared in the saved test response or status", key)
		}
	}
}

// The test of a connection that is not saved hides every secret it sends, as
// the test of an edit does.
func TestPreviewTestHidesEverySecretItSends(t *testing.T) {
	pg := startFakePostgres(t)
	m, _ := openTestManager(t)

	result, body := draftTest(t, m, "/api/connection/test", "postgres://admin:SECRET-PW@"+pg.addr+"/app?sslmode=disable&token=SECRET-TOKEN")
	if login := pg.nextLogin(t); login["password"] != "SECRET-PW" || login["token"] != "SECRET-TOKEN" {
		t.Errorf("the server got %v, want the password and the token", login)
	}
	if result.OK {
		t.Errorf("result = %+v, want the refusal of the server", result)
	}
	checkNoSecret(t, "preview test", body, "SECRET-PW")
	checkNoSecret(t, "preview test", body, "SECRET-TOKEN")
}

// The test of an edit says nothing about the saved connection, so it leaves the
// instance as it was: its DSN and the outcome of its last test.
func TestDraftTestRecordsNothing(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", sqliteFixture(t))
	if code, body := call(t, m, http.MethodPost, "/api/instances/alpha/test", `{}`); code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("test of the saved connection = %d %s", code, body)
	}
	before, err := m.get(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/instances/alpha/connection/test"

	if result, body := draftTest(t, m, path, sqliteFixture(t)); !result.OK {
		t.Errorf("test of another database = %s, want ok", body)
	}
	missing := "sqlite://" + filepath.Join(t.TempDir(), "missing.sqlite")
	if result, body := draftTest(t, m, path, missing); result.OK || result.Error != "sqlite database file does not exist" {
		t.Errorf("test of a missing database = %s, want it to fail", body)
	}

	after, err := m.get(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("a draft test changed the instance from %+v to %+v", before, after)
	}
}

func TestDraftTestErrors(t *testing.T) {
	m, _ := openTestManager(t)
	mustCreate(t, m, "alpha", "postgres://u:SECRET-PW@h/db")
	// Accepted when it was stored, but its query cannot be split for sure.
	mustCreate(t, m, "odd", "postgres://u:SECRET-PW@h/db?a=1;password=SECRET-PW")
	const path = "/api/instances/alpha/connection/test"
	const draft = `{"dsn":"postgres://u@h/db"}`

	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"unknown instance", http.MethodPost, "/api/instances/nobody/connection/test", draft, http.StatusNotFound},
		{"invalid ID", http.MethodPost, "/api/instances/Not%21Valid/connection/test", draft, http.StatusNotFound},
		{"nested path", http.MethodPost, "/api/instances/a/b/connection/test", draft, http.StatusNotFound},
		{"GET", http.MethodGet, path, "", http.StatusMethodNotAllowed},
		{"PUT", http.MethodPut, path, draft, http.StatusMethodNotAllowed},
		{"no dsn", http.MethodPost, path, `{}`, http.StatusBadRequest},
		{"not a dsn", http.MethodPost, path, `{"dsn":"nope"}`, http.StatusBadRequest},
		{"a draft that cannot be taken apart", http.MethodPost, path, `{"dsn":"postgres://u@h/db?a=1;b=2"}`, http.StatusBadRequest},
		{"a saved dsn that cannot be taken apart", http.MethodPost, "/api/instances/odd/connection/test", draft, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := request(t, m, tc.method, tc.path, tc.body, nil)
			assertJSONError(t, rec, tc.want)
			checkNoSecret(t, tc.name, rec.Body.String(), "SECRET-PW")
			if tc.want == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
				t.Errorf("Allow = %q, want POST", rec.Header().Get("Allow"))
			}
		})
	}

	rec := request(t, m, http.MethodPost, path, draft, map[string]string{"Content-Type": "text/plain"})
	assertJSONError(t, rec, http.StatusUnsupportedMediaType)
}
