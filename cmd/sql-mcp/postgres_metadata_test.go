package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
)

// This opt-in test uses only a disposable PostgreSQL fixture on a private
// socket. The UI sends both the listed schema/name and an explicit object type.
func TestManagedPostgresListDescribe(t *testing.T) {
	socket := os.Getenv("SQLX_TEST_PG_SOCKET")
	if socket == "" {
		t.Skip("set SQLX_TEST_PG_SOCKET to the PostgreSQL fixture directory")
	}
	for _, role := range []string{"verifier", "reader", "partial_access", "usage_only"} {
		t.Run(role, func(t *testing.T) {
			dsn := "postgres://" + role + "@/postgres?host=" + url.QueryEscape(socket) + "&port=5432&sslmode=disable"
			db, err := sql.Open("postgres", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// Structure access must not silently grant SELECT on business data.
			if role == "usage_only" {
				if _, err := db.ExecContext(context.Background(), "SELECT * FROM sales.items"); err == nil {
					t.Fatal("the fixture unexpectedly grants access to table data")
				}
			}
			h := newTestManagedHandler(t, "", config.DatabaseConfig{ID: "app", DSN: dsn, MaxIdleConns: 1})
			const path = "/api/instances/app/objects"
			var listed struct {
				Objects []struct{ Schema, Name, Type string }
			}
			decodeAPIResponse(t, h, path+"?page_size=1000", &listed)
			seen := map[string]bool{}
			for _, o := range listed.Objects {
				if o.Type != "table" || o.Name != "items" || o.Schema != "public" && o.Schema != "sales" {
					continue
				}
				seen[o.Schema] = true
				q := url.Values{"object_name": {o.Schema + "." + o.Name}, "object_type": {o.Type}}
				r := doRequest(t, h, http.MethodGet, path+"/describe?"+q.Encode(), nil, h.adminHeaders())
				var d struct {
					Object  struct{ Schema, Name, Type string }
					Columns []struct {
						Name     string
						Type     string
						Nullable string
						Default  any `json:"default_value"`
					}
					Indexes []struct{ Name string }
				}
				if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &d) != nil || d.Object != o || len(d.Columns) == 0 || d.Columns[0].Name != o.Schema+"_id" {
					t.Errorf("%s: invalid table description: %d %s", o.Schema, r.Code, r.Body.String())
					continue
				}
				if len(d.Columns) != 3 || len(d.Indexes) == 0 {
					t.Errorf("%s: missing columns or index", o.Schema)
					continue
				}
				if d.Columns[0].Type != "integer" || d.Columns[0].Nullable != "NO" || d.Columns[0].Default != nil || d.Columns[1].Nullable != "YES" {
					t.Errorf("%s: incorrect type/null/default metadata", o.Schema)
				}
				if o.Schema == "sales" && fmt.Sprint(d.Columns[1].Default) != "'open'::text" {
					t.Error("missing default expression")
				}
			}
			if len(seen) != 2 {
				t.Fatalf("missing test tables, got %v", seen)
			}
			var quoted map[string]any
			q := url.Values{"object_name": {`sales."Report.Items"`}, "object_type": {"table"}}
			decodeAPIResponse(t, h, path+"/describe?"+q.Encode(), &quoted)
			if !strings.Contains(fmt.Sprint(quoted), "report_id") {
				t.Fatal("quoted table did not keep its literal dot")
			}
			var advanced struct {
				Columns []struct {
					Name     string
					Nullable string
					Default  any `json:"default_value"`
				}
			}
			q = url.Values{"object_name": {"public.advanced_meta"}, "object_type": {"table"}}
			decodeAPIResponse(t, h, path+"/describe?"+q.Encode(), &advanced)
			if len(advanced.Columns) != 3 || advanced.Columns[0].Nullable != "NO" || advanced.Columns[1].Default == nil || advanced.Columns[2].Default != nil {
				t.Error("domain nullability or generated/default expression was misreported")
			}
		})
	}
}
