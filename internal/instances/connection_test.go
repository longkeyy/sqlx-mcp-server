package instances

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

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
}

// The connection of an instance from the environment is not the API's to show
// or to combine with an edit.
func TestExternalInstanceHasNoConnectionRoutes(t *testing.T) {
	m, _ := openTestManager(t)
	m.SetExternal([]config.DatabaseConfig{{ID: "alpha", Name: "external", DSN: "postgres://u:SECRET-PW@h/db"}})

	for _, spelling := range []string{"alpha", "ALPHA", "%20alpha", "alpha%20"} {
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/instances/" + spelling + "/connection", ""},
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
