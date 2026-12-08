package routing

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	sqlmcp "github.com/longkeyy/sqlx-mcp-server/internal/server"
)

// wantBase is the direct server's wording for each forwarded tool. Fixed
// endpoints must reuse it verbatim before appending the instance context.
var wantBase = map[string]string{
	toolQuery:          sqlmcp.QueryDescription,
	toolExecute:        sqlmcp.ExecuteDescription,
	toolListObjects:    sqlmcp.ListObjectsDescription,
	toolDescribeObject: sqlmcp.DescribeObjectDescription,
}

func toolDescriptions(tools map[string]map[string]any) map[string]string {
	out := make(map[string]string, len(tools))
	for name, tool := range tools {
		out[name], _ = tool["description"].(string)
	}
	return out
}

func assertDescriptions(t *testing.T, got map[string]string, suffix string) {
	t.Helper()
	if len(got) != len(wantBase) {
		t.Fatalf("got %d tools, want %d: %v", len(got), len(wantBase), got)
	}
	for name, base := range wantBase {
		if want := base + suffix; got[name] != want {
			t.Errorf("%s description =\n  %s\nwant\n  %s", name, got[name], want)
		}
	}
}

// A fixed endpoint names its database and dialect in every tool description.
// The context comes from the registry at tools/list time, so an unreachable
// database is still described and no pool is opened.
func TestFixedToolDescriptionsNameTheDatabase(t *testing.T) {
	registry := newMemRegistry()
	registry.putConfig(config.DatabaseConfig{
		ID:           "broken",
		Name:         "Broken",
		Memo:         "orders replica",
		DSN:          "postgres://user:secret@127.0.0.1:1/shop?connect_timeout=1",
		MaxOpenConns: 2,
		MaxIdleConns: 1,
	})
	h := newHarness(t, registry)

	got := toolDescriptions(h.client(t, "/db/broken/mcp", nil).tools(t))
	assertDescriptions(t, got, ` Current database instance: broken; database: shop (PostgreSQL). Instance memo: "orders replica".`)

	h.router.mu.Lock()
	_, connected := h.router.current["broken"]
	h.router.mu.Unlock()
	if connected {
		t.Fatal("tools/list opened a connection pool")
	}
}

func TestFixedToolDescriptionsFollowTheDialect(t *testing.T) {
	registry := newMemRegistry()
	registry.put("bi", "doris://user:secret@127.0.0.1:1/dw")
	local := markerDSN(t)
	registry.put("local", local)
	h := newHarness(t, registry)

	cases := map[string]string{
		"bi":    ` Current database instance: bi; database: dw (Apache Doris, MySQL-compatible). Instance memo: "test bi".`,
		"local": ` Current database instance: local; database: main (SQLite). Instance memo: "test local".`,
	}
	for id, suffix := range cases {
		got := toolDescriptions(h.client(t, "/db/"+id+"/mcp", nil).tools(t))
		assertDescriptions(t, got, suffix)
	}
	path := strings.TrimPrefix(local, "sqlite://")
	for _, description := range toolDescriptions(h.client(t, "/db/local/mcp", nil).tools(t)) {
		if strings.Contains(description, path) {
			t.Fatalf("description exposes the SQLite path: %s", description)
		}
	}
}

// Registry edits reach established sessions on their next tools/list, and an
// instance whose DSN cannot be parsed keeps the plain descriptions.
func TestFixedToolDescriptionsFollowRegistryChanges(t *testing.T) {
	registry := newMemRegistry()
	registry.put("alpha", "postgres://user:secret@127.0.0.1:1/shop?connect_timeout=1")
	registry.put("odd", "bogus://user:secret@127.0.0.1:1/shop")
	h := newHarness(t, registry)
	session := h.client(t, "/db/alpha/mcp", nil)
	assertDescriptions(t, toolDescriptions(session.tools(t)), ` Current database instance: alpha; database: shop (PostgreSQL). Instance memo: "test alpha".`)

	cfg, err := registry.Resolve(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Memo = "renamed"
	cfg.DSN = "mysql://user:secret@127.0.0.1:1/crm"
	registry.putConfig(cfg)
	assertDescriptions(t, toolDescriptions(session.tools(t)), ` Current database instance: alpha; database: crm (MySQL). Instance memo: "renamed".`)

	assertDescriptions(t, toolDescriptions(h.client(t, "/db/odd/mcp", nil).tools(t)), "")
}

// Managed stdio serves the same fixed server; once its instance is deleted,
// listing falls back to the plain descriptions instead of failing.
func TestFixedServerDescribesDatabaseOverStdio(t *testing.T) {
	ctx := context.Background()
	registry := newMemRegistry()
	registry.put("alpha", "postgres://user:secret@127.0.0.1:1/shop?connect_timeout=1")
	router, err := New(registry)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	fixed, err := router.FixedServer(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.NewInProcessClient(fixed)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	init := mcp.InitializeRequest{}
	init.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	init.Params.ClientInfo = mcp.Implementation{Name: "stdio-descriptions", Version: "1"}
	if _, err = session.Initialize(ctx, init); err != nil {
		t.Fatal(err)
	}
	list := func() map[string]string {
		t.Helper()
		result, err := session.ListTools(ctx, mcp.ListToolsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]string, len(result.Tools))
		for _, tool := range result.Tools {
			out[tool.Name] = tool.Description
		}
		return out
	}

	assertDescriptions(t, list(), ` Current database instance: alpha; database: shop (PostgreSQL). Instance memo: "test alpha".`)
	registry.remove("alpha")
	assertDescriptions(t, list(), "")
}

// The gateway cannot name one database, so its descriptions keep the base
// wording and point the model at list_instances for the target's dialect.
func TestUnifiedToolDescriptionsPointAtListInstances(t *testing.T) {
	h := newHarness(t, newMemRegistry())
	tools := h.client(t, "/mcp", nil).tools(t)
	got := toolDescriptions(tools)
	sqlTools := ` Pass the target in "instance" and write SQL in the dialect that list_instances reports for it.`
	metadataTools := ` Pass the target in "instance".`
	want := map[string]string{
		toolQuery:          sqlmcp.QueryDescription + sqlTools,
		toolExecute:        sqlmcp.ExecuteDescription + sqlTools,
		toolListObjects:    sqlmcp.ListObjectsDescription + metadataTools,
		toolDescribeObject: sqlmcp.DescribeObjectDescription + metadataTools,
	}
	for name, description := range want {
		if got[name] != description {
			t.Errorf("%s description =\n  %s\nwant\n  %s", name, got[name], description)
		}
	}
	if !strings.Contains(got[toolListInstances], "MySQL or PostgreSQL compatibility") {
		t.Errorf("list_instances description does not mention compatibility: %s", got[toolListInstances])
	}
}

func TestListInstancesReportsDialectCompatibility(t *testing.T) {
	registry := newMemRegistry()
	registry.put("bi", "doris://user:secret@127.0.0.1:1/dw")
	registry.put("crm", "postgres://user:secret@127.0.0.1:1/crm")
	h := newHarness(t, registry)

	payload := h.client(t, "/mcp", nil).mustCall(t, toolListInstances, map[string]any{})
	instances, _ := payload["instances"].([]any)
	if len(instances) != 2 {
		t.Fatalf("want two instances, got %v", payload)
	}
	bi, _ := instances[0].(map[string]any)
	crm, _ := instances[1].(map[string]any)
	if bi["dialect"] != "Apache Doris" || bi["compatible_with"] != "MySQL" {
		t.Errorf("bi descriptor = %v", bi)
	}
	if _, ok := crm["compatible_with"]; ok || crm["dialect"] != "PostgreSQL" {
		t.Errorf("crm descriptor = %v", crm)
	}
}
