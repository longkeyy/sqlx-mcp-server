package server

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	_ "modernc.org/sqlite"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestValidateReadQuery(t *testing.T) {
	valid := []string{
		"select * from users",
		"WITH users AS (SELECT 1) SELECT * FROM users",
		"/* comment */ SELECT 'drop table users' AS text",
	}
	for _, stmt := range valid {
		if err := validateReadQuery(stmt); err != nil {
			t.Fatalf("expected valid query %q, got %v", stmt, err)
		}
	}

	invalid := []string{
		"delete from users",
		"select * from users; drop table users",
		"select * from users where id in (delete from users)",
	}
	for _, stmt := range invalid {
		if err := validateReadQuery(stmt); err == nil {
			t.Fatalf("expected invalid query %q", stmt)
		}
	}
}

func TestSQLiteToolsReturnStructuredJSON(t *testing.T) {
	ctx := context.Background()

	app, err := newAppServer(testDatabaseConfig("test", "test-db", sqliteFileDSN(t, "structured")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.close)

	if _, err := app.db.ExecContext(ctx, `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);
INSERT INTO users (name) VALUES ('alice'), ('bob');
CREATE VIEW user_names AS SELECT name FROM users;`); err != nil {
		t.Fatal(err)
	}

	queryResult, err := app.queryToolHandler(ctx, newToolRequest(map[string]interface{}{
		"sql":      "SELECT id, name FROM users ORDER BY id",
		"max_rows": float64(1),
	}))
	if err != nil {
		t.Fatal(err)
	}
	var queryResp queryResponse
	decodeToolJSON(t, queryResult, &queryResp)
	if queryResp.Format != "columnar_rows" || queryResp.RowCount != 1 || !queryResp.Truncated {
		t.Fatalf("unexpected query response: %+v", queryResp)
	}
	if got := queryResp.Columns[0]; got != "id" {
		t.Fatalf("expected first column id, got %q", got)
	}

	listResult, err := app.listObjectsToolHandler(ctx, newToolRequest(nil))
	if err != nil {
		t.Fatal(err)
	}
	var listResp listObjectsResponse
	decodeToolJSON(t, listResult, &listResp)
	if len(listResp.Objects) != 2 {
		t.Fatalf("expected table and view, got %+v", listResp.Objects)
	}

	describeResult, err := app.describeObjectToolHandler(ctx, newToolRequest(map[string]interface{}{
		"object_type": "table",
		"object_name": "users",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var descResp objectDescriptionResponse
	decodeToolJSON(t, describeResult, &descResp)
	if descResp.Object.Type != "table" || descResp.Object.Name != "users" {
		t.Fatalf("unexpected object description: %+v", descResp.Object)
	}
	if len(descResp.Columns) != 2 {
		t.Fatalf("expected two columns, got %+v", descResp.Columns)
	}
}

func TestSQLiteToolHandlersUseInstanceConnection(t *testing.T) {
	ctx := context.Background()
	appA, err := newAppServer(testDatabaseConfig("a", "a", sqliteFileDSN(t, "a")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appA.close)
	appB, err := newAppServer(testDatabaseConfig("b", "b", sqliteFileDSN(t, "b")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appB.close)

	if _, err := appA.db.ExecContext(ctx, `CREATE TABLE only_a (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := appB.db.ExecContext(ctx, `CREATE TABLE only_b (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	resultA, err := appA.listObjectsToolHandler(ctx, newToolRequest(nil))
	if err != nil {
		t.Fatal(err)
	}
	var listA listObjectsResponse
	decodeToolJSON(t, resultA, &listA)
	if !hasObject(listA.Objects, "only_a") || hasObject(listA.Objects, "only_b") {
		t.Fatalf("expected appA to see only only_a, got %+v", listA.Objects)
	}

	resultB, err := appB.listObjectsToolHandler(ctx, newToolRequest(nil))
	if err != nil {
		t.Fatal(err)
	}
	var listB listObjectsResponse
	decodeToolJSON(t, resultB, &listB)
	if !hasObject(listB.Objects, "only_b") || hasObject(listB.Objects, "only_a") {
		t.Fatalf("expected appB to see only only_b, got %+v", listB.Objects)
	}
}

func TestSQLiteExecuteToolReportsAffectedRows(t *testing.T) {
	ctx := context.Background()
	app := newSQLiteApp(t, "execute")
	// Serve every step from one connection, as a long-running server does.
	// SQLite keeps the row count of the last INSERT, UPDATE or DELETE on the
	// connection, so a fresh connection per step would hide a stale count.
	app.db.SetMaxIdleConns(1)
	app.db.SetMaxOpenConns(1)

	// Run in order: each statement depends on the one before it. A statement
	// that changes no rows must not repeat the count before it.
	steps := []struct {
		sql  string
		want string
	}{
		{"CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)", "Operation successful."},
		{"INSERT INTO items (name) VALUES ('a'), ('b')", "Operation successful. Rows affected: 2"},
		{"CREATE INDEX items_name ON items (name)", "Operation successful."},
		{"SELECT name FROM items", "Operation successful."},
		{"UPDATE items SET name = 'c' WHERE id = -1", "Operation successful."},
		{"DELETE FROM items WHERE id = 1", "Operation successful. Rows affected: 1"},
		{"CREATE TABLE more (id INTEGER); INSERT INTO more VALUES (1), (2), (3)", "Operation successful. Rows affected: 3"},
		{"DROP TABLE more", "Operation successful."},
	}
	for _, step := range steps {
		result, err := app.executeToolHandler(ctx, newToolRequest(map[string]interface{}{"sql": step.sql}))
		if err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
		if got := toolResultText(t, result); got != step.want {
			t.Fatalf("%s: got %q, want %q", step.sql, got, step.want)
		}
	}

	var names []string
	rows, err := app.db.QueryContext(ctx, "SELECT name FROM items ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"b"}) {
		t.Fatalf("expected only row b to remain, got %v", names)
	}
}

func TestSQLiteExecuteToolRejectsBadInput(t *testing.T) {
	app := newSQLiteApp(t, "execute-errors")

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"missing sql", nil, "invalid or missing 'sql' parameter"},
		{"non-string sql", map[string]interface{}{"sql": float64(1)}, "invalid or missing 'sql' parameter"},
		{"unknown table", map[string]interface{}{"sql": "INSERT INTO missing_table VALUES (1)"}, "execution failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := app.executeToolHandler(context.Background(), newToolRequest(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got result %+v and error %v", tc.want, result, err)
			}
		})
	}
}

// Drivers other than SQLite take execStatement; SQLite stands in for them here.
func TestExecStatementReturnsDriverRowCount(t *testing.T) {
	ctx := context.Background()
	app := newSQLiteApp(t, "exec-generic")
	if _, err := execStatement(ctx, app.db, "CREATE TABLE items (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if got, err := execStatement(ctx, app.db, "INSERT INTO items VALUES (1), (2)"); err != nil || got != 2 {
		t.Fatalf("got %d rows and error %v, want 2 rows", got, err)
	}
	if _, err := execStatement(ctx, app.db, "INSERT INTO missing_table VALUES (1)"); err == nil {
		t.Fatal("expected an error for a missing table")
	}
}

func TestSQLiteExecuteToolSkipsCanceledRequests(t *testing.T) {
	app := newSQLiteApp(t, "execute-canceled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := app.executeToolHandler(ctx, newToolRequest(map[string]interface{}{"sql": "CREATE TABLE never (id INTEGER)"}))
	if err == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("expected a canceled error, got result %+v and error %v", result, err)
	}
	var tables int
	if err := app.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'never'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("a canceled request created the table")
	}
}

func TestSQLiteListObjectsFiltersByTypeAndPattern(t *testing.T) {
	ctx := context.Background()
	app := newSQLiteApp(t, "list-filters")
	if _, err := app.db.ExecContext(ctx, `CREATE TABLE orders (id INTEGER PRIMARY KEY);
CREATE TABLE order_items (order_id INTEGER);
CREATE TABLE customers (id INTEGER PRIMARY KEY);
CREATE VIEW order_totals AS SELECT order_id, COUNT(*) AS items FROM order_items GROUP BY order_id;`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args map[string]interface{}
		want []string
	}{
		{"pattern ignores case and spans types", map[string]interface{}{"pattern": "^ORDER"}, []string{"order_items", "order_totals", "orders"}},
		{"type narrows a pattern to views", map[string]interface{}{"type": "view", "pattern": "order"}, []string{"order_totals"}},
		{"type ignores case", map[string]interface{}{"type": "TABLE"}, []string{"customers", "order_items", "orders"}},
		{"pattern without matches", map[string]interface{}{"pattern": "^invoice"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := app.listObjectsToolHandler(ctx, newToolRequest(tc.args))
			if err != nil {
				t.Fatal(err)
			}
			var resp listObjectsResponse
			decodeToolJSON(t, result, &resp)
			var got []string
			for _, object := range resp.Objects {
				got = append(got, object.Name)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSQLiteListObjectsRejectsBadFilters(t *testing.T) {
	app := newSQLiteApp(t, "list-errors")

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"invalid pattern", map[string]interface{}{"pattern": "orders("}, "invalid regex pattern"},
		{"unsupported type", map[string]interface{}{"type": "index"}, "unsupported object type: index"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := app.listObjectsToolHandler(context.Background(), newToolRequest(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got result %+v and error %v", tc.want, result, err)
			}
		})
	}
}

func TestSQLiteDescribeObjectResolvesTypes(t *testing.T) {
	ctx := context.Background()
	app := newSQLiteApp(t, "describe")
	if _, err := app.db.ExecContext(ctx, `CREATE TABLE orders (id INTEGER PRIMARY KEY, total REAL);
CREATE VIEW big_orders AS SELECT id FROM orders WHERE total > 100;`); err != nil {
		t.Fatal(err)
	}

	viewResult, err := app.describeObjectToolHandler(ctx, newToolRequest(map[string]interface{}{
		"object_type": "VIEW",
		"object_name": "big_orders",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var view objectDescriptionResponse
	decodeToolJSON(t, viewResult, &view)
	if view.Object.Type != "view" || view.Object.Name != "big_orders" || !strings.Contains(view.Definition, "CREATE VIEW big_orders") {
		t.Fatalf("unexpected view description: %+v", view)
	}

	// Without a type every kind is tried. SQLite has no procedures or
	// functions, so a table name resolves to the table alone.
	tableResult, err := app.describeObjectToolHandler(ctx, newToolRequest(map[string]interface{}{
		"object_name": " orders ",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var table objectDescriptionResponse
	decodeToolJSON(t, tableResult, &table)
	if table.Object.Type != "table" || table.Object.Name != "orders" || len(table.Columns) != 2 {
		t.Fatalf("unexpected table description: %+v", table)
	}
}

func TestSQLiteDescribeObjectRejectsBadInput(t *testing.T) {
	app := newSQLiteApp(t, "describe-errors")
	if _, err := app.db.ExecContext(context.Background(), `CREATE TABLE orders (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"missing name", nil, "invalid or missing 'object_name' parameter"},
		{"blank name", map[string]interface{}{"object_name": "  "}, "invalid or empty 'object_name' parameter"},
		{"unsupported type", map[string]interface{}{"object_type": "trigger", "object_name": "orders"}, "unsupported object type: trigger"},
		{"procedure on SQLite", map[string]interface{}{"object_type": "procedure", "object_name": "orders"}, "SQLite does not support stored procedures"},
		{"function on SQLite", map[string]interface{}{"object_type": "function", "object_name": "orders"}, "SQLite does not support user-defined functions"},
		{"missing table", map[string]interface{}{"object_type": "table", "object_name": "nope"}, "table 'nope' not found"},
		{"missing view", map[string]interface{}{"object_type": "view", "object_name": "orders"}, "view 'orders' not found"},
		{"missing object", map[string]interface{}{"object_name": "nope"}, "object 'nope' not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := app.describeObjectToolHandler(context.Background(), newToolRequest(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got result %+v and error %v", tc.want, result, err)
			}
		})
	}
}

func TestQualifiedMetadataNamesKeepQuotedDots(t *testing.T) {
	for _, tc := range []struct {
		text string
		want qualifiedObjectName
	}{
		{`sales.items`, qualifiedObjectName{"sales", "items"}},
		{`sales."Report.Items"`, qualifiedObjectName{"sales", "Report.Items"}},
		{`"sales.eu"."Report""Items"`, qualifiedObjectName{"sales.eu", `Report"Items`}},
		{`"only.name"`, qualifiedObjectName{"", "only.name"}},
		{"`sales.eu`.`Report.Items`", qualifiedObjectName{"sales.eu", "Report.Items"}},
		{`[sales.eu].[Report.Items]`, qualifiedObjectName{"sales.eu", "Report.Items"}},
	} {
		if got := parseQualifiedObjectName(tc.text); got != tc.want {
			t.Errorf("parse %q = %+v, want %+v", tc.text, got, tc.want)
		}
	}
}

func newSQLiteApp(t *testing.T, id string) *AppServer {
	t.Helper()
	app, err := newAppServer(testDatabaseConfig(id, id, sqliteFileDSN(t, id)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.close)
	return app
}

func toolResultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("empty tool result")
	}
	content, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content type %T", result.Content[0])
	}
	return content.Text
}

func newToolRequest(args map[string]interface{}) mcp.CallToolRequest {
	if args == nil {
		args = map[string]interface{}{}
	}
	return mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: args,
		},
	}
}

func decodeToolJSON(t *testing.T, result *mcp.CallToolResult, target interface{}) {
	t.Helper()
	text := toolResultText(t, result)
	if err := json.Unmarshal([]byte(text), target); err != nil {
		t.Fatalf("invalid JSON %q: %v", text, err)
	}
}

func hasObject(objects []objectInfo, name string) bool {
	for _, object := range objects {
		if object.Name == name {
			return true
		}
	}
	return false
}

func sqliteFileDSN(t *testing.T, name string) string {
	t.Helper()
	return "sqlite://" + t.TempDir() + "/" + name + ".db"
}

func testDatabaseConfig(id, name, dsn string) config.DatabaseConfig {
	return config.DatabaseConfig{
		ID:           id,
		Name:         name,
		DSN:          dsn,
		MaxOpenConns: 25,
		MaxIdleConns: 1,
	}
}
