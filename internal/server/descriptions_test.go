package server

import (
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/dsn"
)

func TestDatabaseContextDescribe(t *testing.T) {
	tests := []struct {
		name string
		ctx  DatabaseContext
		want string
	}{
		{
			name: "all fields",
			ctx:  DatabaseContext{InstanceID: "reporting", Database: "warehouse", Driver: dsn.DriverPostgres, Version: "16.2", Memo: "analytics and BI replica"},
			want: `Current database instance: reporting; database: warehouse (PostgreSQL 16.2). Instance memo: "analytics and BI replica".`,
		},
		{
			name: "no version",
			ctx:  DatabaseContext{InstanceID: "sales", Database: "shop", Driver: dsn.DriverPostgres},
			want: "Current database instance: sales; database: shop (PostgreSQL).",
		},
		{
			name: "no database name",
			ctx:  DatabaseContext{InstanceID: "x", Driver: dsn.DriverMySQL},
			want: "Current database instance: x (MySQL).",
		},
		{
			name: "compatible engine",
			ctx:  DatabaseContext{InstanceID: "bi", Database: "dw", Driver: dsn.DriverDoris, Version: "2.1.0"},
			want: "Current database instance: bi; database: dw (Apache Doris 2.1.0, MySQL-compatible).",
		},
		{
			name: "escaped memo",
			ctx:  DatabaseContext{InstanceID: "reporting", Database: "warehouse", Driver: dsn.DriverPostgres, Memo: " say \"hi\"\nnow "},
			want: `Current database instance: reporting; database: warehouse (PostgreSQL). Instance memo: "say \"hi\"\nnow".`,
		},
		{
			name: "blank memo and padded version",
			ctx:  DatabaseContext{InstanceID: "local", Database: "main", Driver: dsn.DriverSQLite, Version: " 3.46.0 ", Memo: "  "},
			want: "Current database instance: local; database: main (SQLite 3.46.0).",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.ctx.Describe(); got != tt.want {
				t.Fatalf("Describe() =\n  %s\nwant\n  %s", got, tt.want)
			}
		})
	}
}

// ContextFromDSN describes an instance without connecting to it, so the
// gateway can advertise the dialect even for an unreachable database. It must
// never leak credentials or a SQLite file path.
func TestContextFromDSN(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"postgres://app:secret@db:5432/shop?sslmode=disable", `Current database instance: sales; database: shop (PostgreSQL). Instance memo: "orders".`},
		{"sqlite:///var/lib/app/data.db", `Current database instance: sales; database: main (SQLite). Instance memo: "orders".`},
		{"mysql://app:secret@db:3306", `Current database instance: sales (MySQL). Instance memo: "orders".`},
		{"doris://app:secret@db:9030/dw", `Current database instance: sales; database: dw (Apache Doris, MySQL-compatible). Instance memo: "orders".`},
		{"sqlserver://sa:secret@db:1433/SQLEXPRESS?database=crm", `Current database instance: sales; database: crm (SQL Server). Instance memo: "orders".`},
	}
	for _, tt := range tests {
		cfg, err := dsn.Parse(tt.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", dsn.Mask(tt.raw), err)
		}
		got := ContextFromDSN("sales", "orders", cfg).Describe()
		if got != tt.want {
			t.Errorf("ContextFromDSN(%q) =\n  %s\nwant\n  %s", dsn.Mask(tt.raw), got, tt.want)
		}
		for _, leak := range []string{"secret", "/var/lib", "SQLEXPRESS"} {
			if strings.Contains(got, leak) {
				t.Errorf("ContextFromDSN(%q) leaks %q: %s", dsn.Mask(tt.raw), leak, got)
			}
		}
	}
}

// The direct server appends the live context to the shared base wording, so
// it and the gateway's fixed endpoints describe tools the same way.
func TestDirectServerDescribesItsDatabase(t *testing.T) {
	cfg := testDatabaseConfig("local", "local-db", sqliteFileDSN(t, "describe"))
	cfg.Memo = "fixture"
	app, err := newAppServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.close()

	base := map[string]string{
		"query":           QueryDescription,
		"execute":         ExecuteDescription,
		"list_objects":    ListObjectsDescription,
		"describe_object": DescribeObjectDescription,
	}
	tools := app.MCPServer().ListTools()
	if len(tools) != len(base) {
		t.Fatalf("got %d tools, want %d", len(tools), len(base))
	}
	for name, prefix := range base {
		tool := tools[name]
		if tool == nil {
			t.Fatalf("missing tool %q", name)
		}
		got := tool.Tool.Description
		if !strings.HasPrefix(got, prefix+" Current database instance: local; database: main (SQLite 3.") {
			t.Errorf("%s description = %q", name, got)
		}
		if !strings.HasSuffix(got, `). Instance memo: "fixture".`) {
			t.Errorf("%s description lacks the memo: %q", name, got)
		}
	}
}
