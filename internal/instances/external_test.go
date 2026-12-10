package instances

import (
	"context"
	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExternalOverlay(t *testing.T) {
	m, dir := openTestManager(t)
	mustCreate(t, m, "alpha", sqliteFixture(t))
	dsn := sqliteFixture(t)
	m.SetExternal([]config.DatabaseConfig{{ID: "alpha", Name: "external", DSN: dsn}})
	c, e := m.Resolve(context.Background(), "alpha")
	if e != nil || c.DSN != dsn {
		t.Fatal(c, e)
	}
	cs, e := m.List(context.Background())
	if e != nil || len(cs) != 1 || cs[0].Name != "external" {
		t.Fatal(cs, e)
	}
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		code, _ := call(t, m, method, "/api/instances/alpha", `{"name":"changed"}`)
		if code != 403 {
			t.Fatal(method, code)
		}
	}
	code, body := call(t, m, http.MethodGet, "/api/instances", "")
	if code != 200 || strings.Contains(body, dsn) || !strings.Contains(body, `"source":"external"`) {
		t.Fatal(code, body)
	}
	m.SetExternal([]config.DatabaseConfig{{ID: "outside", DSN: dsn}})
	code, body = call(t, m, http.MethodPut, "/api/settings/default", `{"instance":"outside"}`)
	if code != 200 {
		t.Fatal(code, body)
	}
	n, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer n.Close()
	id, e := n.Default(context.Background())
	if e != nil || id != "outside" {
		t.Fatal(id, e)
	}
	m.Close()
	if _, e = m.Resolve(context.Background(), "outside"); e == nil {
		t.Fatal("closed manager resolved external")
	}
}

// An instance from the environment is read-only and nothing may drop its
// grants, however its ID is written in the URL. The item routes accept an ID
// in any case and with blanks around it, so the protection has to see it the
// same way.
func TestExternalInstanceIsProtectedWhateverTheSpellingOfItsID(t *testing.T) {
	m, _ := openTestManager(t)
	log := &forgetLog{m: m}
	m.SetForget(log.forget)
	// A stored instance with the same ID is hidden behind the external one.
	mustCreate(t, m, "alpha", sqliteFixture(t))
	m.SetExternal([]config.DatabaseConfig{{ID: "alpha", Name: "external", DSN: sqliteFixture(t)}})
	forgotten := len(log.seen())

	for _, spelling := range []string{"alpha", "ALPHA", "Alpha", "%20alpha", "alpha%20", "ALPHA/"} {
		for _, method := range []string{http.MethodPatch, http.MethodDelete} {
			path := "/api/instances/" + spelling
			rec := request(t, m, method, path, `{"name":"changed"}`, nil)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d %s, want 403 (read-only)", method, path, rec.Code, rec.Body.String())
			}
		}
		rec := request(t, m, http.MethodGet, "/api/instances/"+spelling, "", nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"source":"external"`) {
			t.Errorf("GET /api/instances/%s = %d %s, want the external instance", spelling, rec.Code, rec.Body.String())
		}
	}

	if got := len(log.seen()); got != forgotten {
		t.Errorf("grants were dropped %d time(s) by requests that must be refused", got-forgotten)
	}
	if _, err := m.get(context.Background(), "alpha"); err != nil {
		t.Errorf("the stored record behind the external instance was changed: %v", err)
	}
}

func TestStrictOriginAndTrailingJSON(t *testing.T) {
	for _, origin := range []string{"https://example.com", "ftp://example.com", "http://user@example.com", "http://example.com/path", "http://example.com?x=1"} {
		r := httptest.NewRequest("POST", "http://example.com/api/instances", nil)
		r.Header.Set("Origin", origin)
		if originAllowed(r) {
			t.Fatal("accepted", origin)
		}
	}
	m, _ := openTestManager(t)
	for _, body := range []string{`{"instance":"x"} {}`, `{"instance":"x"}]`} {
		code, _ := call(t, m, http.MethodPut, "/api/settings/default", body)
		if code != 400 {
			t.Fatal(code)
		}
	}
}
