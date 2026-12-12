package server

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

type deniedMetadata struct{}

func (deniedMetadata) Error() string    { return "driver text with a secret" }
func (deniedMetadata) SQLState() string { return "42501" }

func TestMetadataDiagnosticsAreFixedMessages(t *testing.T) {
	for _, tc := range []struct{ err, want error }{
		{nil, nil},
		{fmt.Errorf("missing secret: %w", ErrMetadataInvisible), ErrMetadataInvisible},
		{fmt.Errorf("query failed: %w", deniedMetadata{}), ErrMetadataPermission},
		{errors.New("arbitrary driver text with a secret"), ErrMetadataQuery},
	} {
		var got error
		ctx := WithMetadataDiagnostics(context.Background(), func(err error) { got = err })
		handler := metadataHandler(func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, tc.err
		})
		_, err := handler(ctx, mcp.CallToolRequest{})
		if err != tc.err || got != tc.want {
			t.Errorf("handler error=%v diagnostic=%v, want %v", err, got, tc.want)
		}
		// Ordinary MCP calls still see their original error; diagnostics never
		// alter the MCP contract or require an observer.
		if _, err = handler(context.Background(), mcp.CallToolRequest{}); err != tc.err {
			t.Fatal("changed the ordinary tool error")
		}
	}
}
