package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync/atomic"

	sqlmcp "github.com/longkeyy/sqlx-mcp-server/internal/server"
	"github.com/mark3labs/mcp-go/mcp"
)

// hopSequence numbers the JSON-RPC requests the router sends to an instance's
// baseline MCP server.
var hopSequence atomic.Uint64

// nextHopID returns the JSON-RPC ID for one hop from the router to the
// instance's baseline MCP server. The baseline tools never inspect it, but the
// server refuses a request whose ID is still in flight for the same session,
// so no two hops may share one: calls from one session run at once, and so do
// the calls of the metadata API, which has no session at all. The IDs are
// strings, which no client's own numeric ID can equal.
func nextHopID() string {
	return "sqlx-hop-" + strconv.FormatUint(hopSequence.Add(1), 10)
}

// callInstance forwards one tools/call to the baseline MCP server that owns the
// target instance. The call travels as a real JSON-RPC message through
// HandleMessage rather than invoking the tool handler directly, so the
// baseline's registry lookup, hook pipeline and error formatting are the ones
// in effect. The context carries the caller's identity and cancellation.
//
// A JSON-RPC error from the baseline (unknown tool, unparsable request) becomes
// a failed tool result: the router always reports failures for the endpoint the
// client actually called, never as a transport error.
func (r *Router) callInstance(ctx context.Context, id, name string, arguments map[string]any) (*mcp.CallToolResult, error) {
	if err := r.authorizeTool(ctx, id, name); err != nil {
		return toolError("%v", err), nil
	}

	return r.forwardInstance(ctx, id, name, arguments)
}

// CallMetadata serves the trusted admin metadata API; it cannot execute SQL.
// It checks no credential: the caller must have admitted the admin before
// invoking it, as serve does by putting every /api route behind the admin credentials.
func (r *Router) CallMetadata(ctx context.Context, id, name string, arguments map[string]any) (*mcp.CallToolResult, error) {
	if name != "list_objects" && name != "describe_object" {
		return nil, fmt.Errorf("metadata tool is not allowed")
	}
	var diagnostic error
	ctx = sqlmcp.WithMetadataDiagnostics(ctx, func(err error) { diagnostic = err })
	result, err := r.forwardInstance(ctx, id, name, arguments)
	if diagnostic != nil {
		return nil, diagnostic
	}
	return result, err
}

func (r *Router) forwardInstance(ctx context.Context, id, name string, arguments map[string]any) (*mcp.CallToolResult, error) {
	cfg, err := r.registry.Resolve(ctx, id)
	if err != nil {
		_ = r.forget(id)
		return toolError("unknown instance %q: %v", id, err), nil
	}
	if cfg.ID == "" {
		cfg.ID = id
	}
	entry, err := r.acquire(ctx, cfg)
	if err != nil {
		return toolError("instance %q is unavailable: %v", id, err), nil
	}
	defer r.release(entry)

	request, err := hopRequest(name, arguments)
	if err != nil {
		return toolError("failed to encode the %q call: %v", name, err), nil
	}

	response := entry.app.MCPServer().HandleMessage(ctx, request)
	switch message := response.(type) {
	case nil:
		return toolError("instance %q returned no response for %q", id, name), nil
	case mcp.JSONRPCError:
		return toolError("%s", message.Error.Message), nil
	case mcp.JSONRPCResponse:
		result, err := toolResultFrom(message.Result)
		if err != nil {
			return toolError("instance %q returned an invalid %q result: %v", id, name, err), nil
		}
		return tagResult(result, id), nil
	default:
		return toolError("instance %q returned an unexpected %T response for %q", id, response, name), nil
	}
}

// hopRequest builds the tools/call message for one hop to a baseline server.
func hopRequest(name string, arguments map[string]any) ([]byte, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	return json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      nextHopID(),
		"method":  mcp.MethodToolsCall,
		"params": map[string]any{
			"name":      name,
			"arguments": arguments,
		},
	})
}

// toolResultFrom normalizes the Result field of a JSON-RPC response. mcp-go
// returns the concrete *mcp.CallToolResult for tools/call; the map and raw
// forms are accepted so a transport that re-encodes the message still works.
func toolResultFrom(value any) (*mcp.CallToolResult, error) {
	switch typed := value.(type) {
	case *mcp.CallToolResult:
		if typed == nil {
			return nil, fmt.Errorf("empty result")
		}
		return typed, nil
	case mcp.CallToolResult:
		return &typed, nil
	case json.RawMessage:
		return mcp.ParseCallToolResult(&typed)
	case map[string]any:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return nil, err
		}
		raw := json.RawMessage(encoded)
		return mcp.ParseCallToolResult(&raw)
	default:
		return nil, fmt.Errorf("unsupported result type %T", value)
	}
}
