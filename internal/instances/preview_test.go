package instances

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewConnectionWithoutPersistence(t *testing.T) {
	m, _ := openTestManager(t)
	missing := filepath.Join(t.TempDir(), "missing.sqlite")
	existing := filepath.Join(t.TempDir(), "existing.sqlite")
	db, err := sql.Open("sqlite", existing)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Ping(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, tc := range []struct {
		dsn string
		ok  bool
	}{
		{"sqlite://:memory:", true}, {"sqlite://" + existing, true}, {"sqlite://" + missing, false},
		{"postgres://alice:very-secret@127.0.0.1:1/db?connect_timeout=1", false},
	} {
		body, _ := json.Marshal(map[string]string{"dsn": tc.dsn})
		res := request(t, m, http.MethodPost, "/api/connection/test", string(body), nil)
		if res.Code != 200 {
			t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
		}
		var result struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.OK != tc.ok {
			t.Fatalf("ok=%v error=%s", result.OK, result.Error)
		}
		if strings.Contains(res.Body.String(), "very-secret") {
			t.Fatal("password leaked")
		}
		list, err := m.List(context.Background())
		if err != nil || len(list) != 0 {
			t.Fatalf("preview persisted: %v %v", list, err)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("preview created file: %v", err)
	}
}
func TestPreviewValidationAndOrigin(t *testing.T) {
	m, _ := openTestManager(t)
	for _, tc := range []struct {
		method, body string
		headers      map[string]string
		status       int
	}{
		{"GET", "", nil, 405},
		{"POST", `{"dsn":"sqlite://:memory:"}`, map[string]string{"Origin": "https://evil.invalid"}, 403},
		{"POST", `{"dsn":"bogus://user:secret@host"}`, nil, 400},
		{"POST", `{`, nil, 400},
		{"POST", `{"dsn":"sqlite://:memory:"} {}`, nil, 400},
		{"POST", `{"dsn":"` + strings.Repeat("x", maxBodyBytes) + `"}`, nil, 413},
	} {
		res := request(t, m, tc.method, "/api/connection/test", tc.body, tc.headers)
		if res.Code != tc.status {
			t.Fatalf("status=%d want=%d body=%s", res.Code, tc.status, res.Body.String())
		}
		if strings.Contains(res.Body.String(), "secret") {
			t.Fatal("password leaked")
		}
	}
}
