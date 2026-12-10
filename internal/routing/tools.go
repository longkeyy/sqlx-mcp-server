package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/longkeyy/sqlx-mcp-server/internal/dsn"
	sqlmcp "github.com/longkeyy/sqlx-mcp-server/internal/server"
)

const (
	toolQuery          = "query"
	toolExecute        = "execute"
	toolListObjects    = "list_objects"
	toolDescribeObject = "describe_object"
	toolListInstances  = "list_instances"
)

// The gateway serves many databases, so its descriptions cannot name one.
// They keep the base wording and send the model to list_instances for the
// target's dialect.
const (
	selectorHint = ` Pass the target in "instance".`
	dialectHint  = ` Pass the target in "instance" and write SQL in the dialect that list_instances reports for it.`
)

// unifiedTools returns the gateway tool definitions. They keep the baseline
// tool names, description wording and arguments from internal/server and add
// one required "instance" selector.
func unifiedTools() []mcp.Tool {
	return []mcp.Tool{
		mcp.NewTool(toolQuery,
			mcp.WithDescription(sqlmcp.QueryDescription+dialectHint),
			mcp.WithString("instance",
				mcp.Required(),
				mcp.Description("Database instance ID to route this call to (see list_instances)"),
			),
			mcp.WithString("sql",
				mcp.Required(),
				mcp.Description("Read-oriented SQL query to execute"),
			),
			mcp.WithNumber("max_rows",
				mcp.Description("Maximum number of rows to return (default: 1000)"),
			),
		),
		mcp.NewTool(toolExecute,
			mcp.WithDescription(sqlmcp.ExecuteDescription+dialectHint),
			mcp.WithString("instance",
				mcp.Required(),
				mcp.Description("Database instance ID to route this call to (see list_instances)"),
			),
			mcp.WithString("sql",
				mcp.Required(),
				mcp.Description("SQL statement to execute"),
			),
		),
		mcp.NewTool(toolListObjects,
			mcp.WithNumber("page_size", mcp.Description("Page size: integer 1..1000; default 1000")),
			mcp.WithString("cursor", mcp.Description("Opaque continuation cursor from previous page")),
			mcp.WithBoolean("group_shards", mcp.Description("Collapse table series whose names differ only by a numeric, hex, or date suffix (shards, partitions); default true")),
			mcp.WithString("group_id", mcp.Description("Expand a table group into real members")),
			mcp.WithDescription(sqlmcp.ListObjectsDescription+selectorHint),
			mcp.WithString("instance",
				mcp.Required(),
				mcp.Description("Database instance ID to route this call to (see list_instances)"),
			),
			mcp.WithString("type",
				mcp.Description("Object type to list: table, view, procedure, function, or all (default: all)"),
			),
			mcp.WithString("pattern",
				mcp.Description("Regex pattern to filter object names (e.g., 'user.*' for tables starting with user)"),
			),
		),
		mcp.NewTool(toolDescribeObject,
			mcp.WithDescription(sqlmcp.DescribeObjectDescription+selectorHint),
			mcp.WithString("instance",
				mcp.Required(),
				mcp.Description("Database instance ID to route this call to (see list_instances)"),
			),
			mcp.WithString("object_type",
				mcp.Description("Type of object: table, view, procedure, function. If not specified, searches all types."),
			),
			mcp.WithString("object_name",
				mcp.Required(),
				mcp.Description("Name of the object"),
			),
		),
	}
}

// baseDescriptions is the direct server's wording for each forwarded tool.
// Fixed endpoints advertise it and append the bound instance's context when a
// client lists tools.
var baseDescriptions = map[string]string{
	toolQuery:          sqlmcp.QueryDescription,
	toolExecute:        sqlmcp.ExecuteDescription,
	toolListObjects:    sqlmcp.ListObjectsDescription,
	toolDescribeObject: sqlmcp.DescribeObjectDescription,
}

// fixedTools derives the /db/{id}/... schemas from the unified ones by dropping
// the instance selector. Deriving instead of restating keeps the two schemas in
// lockstep: a baseline argument added to one shows up in both. Descriptions use
// the base wording, which never mentions the selector.
func fixedTools() []mcp.Tool {
	unified := unifiedTools()
	fixed := make([]mcp.Tool, len(unified))
	for i, tool := range unified {
		schema := mcp.ToolInputSchema{
			Type:       tool.InputSchema.Type,
			Properties: make(map[string]any, len(tool.InputSchema.Properties)),
			Required:   make([]string, 0, len(tool.InputSchema.Required)),
		}
		for name, property := range tool.InputSchema.Properties {
			if name == "instance" {
				continue
			}
			schema.Properties[name] = property
		}
		for _, name := range tool.InputSchema.Required {
			if name == "instance" {
				continue
			}
			schema.Required = append(schema.Required, name)
		}
		tool.InputSchema = schema
		tool.Description = baseDescriptions[tool.Name]
		fixed[i] = tool
	}
	return fixed
}

// buildUnifiedServer creates the gateway server mounted at /mcp and /sse.
// Discovery and every tool call resolve the registry at call time, so no
// database connection exists until a client targets an instance.
func (r *Router) buildUnifiedServer() *mcpserver.MCPServer {
	s := mcpserver.NewMCPServer("sqlx-mcp-gateway", "1.0.0")
	s.AddTool(mcp.NewTool(toolListInstances,
		mcp.WithDescription("List the database instances available through this gateway. Returns IDs, names, dialects (with MySQL or PostgreSQL compatibility for derived engines), memos and availability. Credentials and DSNs are never exposed."),
	), r.listInstancesHandler)
	for _, tool := range unifiedTools() {
		name := tool.Name
		s.AddTool(tool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return r.handleUnifiedTool(ctx, name, request)
		})
	}
	return s
}

// buildFixedServer creates the server for /db/{id}/... The instance is bound to
// the URL, so the schemas have no selector and supplying one is rejected.
func (r *Router) buildFixedServer(id string) *mcpserver.MCPServer {
	s := mcpserver.NewMCPServer("sqlx-mcp-gateway", "1.0.0", mcpserver.WithToolFilter(r.describeFixedTools(id)))
	for _, tool := range fixedTools() {
		name := tool.Name
		s.AddTool(tool, func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return r.handleFixedTool(ctx, id, name, request)
		})
	}
	return s
}

// describeFixedTools appends the bound instance's database, dialect and memo
// to every tool description each time a client lists tools. It reads the
// registry, never the database, so discovery works for unreachable instances
// and instance edits show up on the next listing. If the instance cannot be
// resolved or its DSN parsed, the base descriptions are returned unchanged.
// The listed tools are copies, so editing them leaves the registered
// definitions alone.
func (r *Router) describeFixedTools(id string) mcpserver.ToolFilterFunc {
	return func(ctx context.Context, tools []mcp.Tool) []mcp.Tool {
		cfg, err := r.registry.Resolve(ctx, id)
		if err != nil {
			return tools
		}
		parsed, err := dsn.Parse(cfg.DSN)
		if err != nil {
			return tools
		}
		current := " " + sqlmcp.ContextFromDSN(id, cfg.Memo, parsed).Describe()
		for i := range tools {
			tools[i].Description += current
		}
		return tools
	}
}

// instanceDescriptor is the public discovery record. It intentionally carries
// no DSN or credential material.
type instanceDescriptor struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Dialect string `json:"dialect,omitempty"`
	// CompatibleWith is the dialect family of a derived engine, for example
	// "MySQL" for Apache Doris; empty for MySQL, PostgreSQL and standalone
	// dialects.
	CompatibleWith string `json:"compatible_with,omitempty"`
	Memo           string `json:"memo,omitempty"`
	Status         string `json:"status"`
}

type listInstancesResponse struct {
	Instances []instanceDescriptor `json:"instances"`
}

// listInstancesHandler is discovery on the unified endpoint. It lists only the
// instances in the caller's scope, and fails whole when the scope cannot be
// read. Status only reports what the registry knows ("available"); probing
// each database during discovery would slow the call down and turn one broken
// instance into a failed listing.
func (r *Router) listInstancesHandler(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := r.authorizeTool(ctx, "", toolListInstances); err != nil {
		return toolError("%v", err), nil
	}
	reachable, err := r.reachable(ctx)
	if err != nil {
		// Like the fixed endpoints, say that the scope could not be read and
		// keep the cause, which may name the token store, to ourselves.
		return toolError("failed to list instances: cannot check which instances this token reaches"), nil
	}
	configs, err := r.registry.List(ctx)
	if err != nil {
		return toolError("failed to list instances: %v", err), nil
	}
	instances := make([]instanceDescriptor, 0, len(configs))
	for _, cfg := range configs {
		if !reachable(cfg.ID) {
			continue
		}
		descriptor := instanceDescriptor{ID: cfg.ID, Name: cfg.Name, Memo: cfg.Memo, Status: "available"}
		if parsed, parseErr := dsn.Parse(cfg.DSN); parseErr == nil {
			descriptor.Dialect = parsed.Driver.DisplayName()
			descriptor.CompatibleWith = parsed.Driver.CompatibleWith()
		}
		instances = append(instances, descriptor)
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].ID < instances[j].ID })
	encoded, err := json.MarshalIndent(listInstancesResponse{Instances: instances}, "", "  ")
	if err != nil {
		return toolError("failed to encode the instance list: %v", err), nil
	}
	return mcp.NewToolResultText(string(encoded)), nil
}

// handleUnifiedTool routes one call on /mcp or /sse. The instance argument is
// mandatory and names exactly one target; there is deliberately no default and
// no switch_instance state, so concurrent callers cannot observe each other's
// selection.
func (r *Router) handleUnifiedTool(ctx context.Context, name string, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	arguments := request.GetArguments()
	raw, supplied := arguments["instance"]
	instance, ok := raw.(string)
	instance = strings.TrimSpace(instance)
	if !supplied || !ok || instance == "" {
		return toolError("missing required argument %q: name the target instance (see %s)", "instance", toolListInstances), nil
	}
	return r.callInstance(ctx, instance, name, withoutInstance(arguments))
}

// handleFixedTool routes one call on /db/{id}/mcp or /db/{id}/sse. The path
// binding is authoritative: an "instance" argument is an error rather than an
// override, and the registry is resolved for the bound ID at call time.
func (r *Router) handleFixedTool(ctx context.Context, id, name string, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	arguments := request.GetArguments()
	if _, supplied := arguments["instance"]; supplied {
		return toolError("argument %q is not supported on this fixed-instance endpoint; the instance is selected by the URL", "instance"), nil
	}
	return r.callInstance(ctx, id, name, arguments)
}

// authorizeTool runs the configured authorizer before a tool does any work,
// with the target instance ("" for none). It sees the request context, so
// token middleware can attach identity on both transports; a missing identity
// is a denial, not a bypass.
func (r *Router) authorizeTool(ctx context.Context, instance, name string) error {
	if r.authorize == nil {
		return nil
	}
	if err := r.authorize(ctx, instance, name); err != nil {
		return fmt.Errorf("tool %q is not authorized: %w", name, err)
	}
	return nil
}

// withoutInstance returns a copy of arguments with the gateway-only selector
// removed, so the baseline schema sees exactly its original argument set. The
// caller's map is left untouched.
func withoutInstance(arguments map[string]any) map[string]any {
	trimmed := make(map[string]any, len(arguments))
	for key, value := range arguments {
		if key == "instance" {
			continue
		}
		trimmed[key] = value
	}
	return trimmed
}
