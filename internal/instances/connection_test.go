package instances

import (
	"encoding/json"
	"net/http"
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
