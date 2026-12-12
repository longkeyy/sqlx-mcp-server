package server

import (
	"context"
	"errors"

	"github.com/mark3labs/mcp-go/mcp"
)

// These diagnostics contain no database error text. MCP clients retain their
// existing errors; the trusted management caller can receive a safe category
// before the MCP transport flattens the underlying error.
var (
	ErrMetadataInvisible  = errors.New("table not found or columns are not visible to the database role")
	ErrMetadataPermission = errors.New("the database role cannot read this object's metadata")
	ErrMetadataQuery      = errors.New("could not read object metadata; check the database version and metadata permissions")
)

type metadataDiagnosticKey struct{}

// WithMetadataDiagnostics observes safe failures from metadata tools only.
func WithMetadataDiagnostics(ctx context.Context, report func(error)) context.Context {
	return context.WithValue(ctx, metadataDiagnosticKey{}, report)
}

func metadataHandler(handler ToolHandlerFunc) func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result, err := handler(ctx, request)
		if report, ok := ctx.Value(metadataDiagnosticKey{}).(func(error)); ok && report != nil && err != nil {
			diagnostic := ErrMetadataQuery
			var state interface{ SQLState() string }
			switch {
			case errors.Is(err, ErrMetadataInvisible):
				diagnostic = ErrMetadataInvisible
			case errors.As(err, &state) && state.SQLState() == "42501":
				diagnostic = ErrMetadataPermission
			}
			report(diagnostic)
		}
		return result, err
	}
}
