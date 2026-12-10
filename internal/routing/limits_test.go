package routing

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// maxRequestBody is the largest request body the HTTP transports take. mcp-go
// enforces it and the documentation states it, so a library upgrade that moved
// the bound fails here, before the documentation goes stale.
const maxRequestBody = 4 << 20

// initializeOfSize returns an initialize request that is size bytes long.
func initializeOfSize(size int) string {
	const head = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"`
	const tail = `","version":"1"}}}`
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

func TestRequestBodyLimit(t *testing.T) {
	h := hostHarness(t)
	unifiedStream := dialSSE(t, h.base, "/sse")
	fixedStream := dialSSE(t, h.base, "/db/alpha/sse")

	for _, tc := range []struct {
		name     string
		url      string
		accepted int
	}{
		{"unified streamable", h.base + "/mcp", http.StatusOK},
		{"fixed streamable", h.base + "/db/alpha/mcp", http.StatusOK},
		{"unified message", unifiedStream.messageURL, http.StatusAccepted},
		{"fixed message", fixedStream.messageURL, http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			post := func(size int) (int, string) {
				t.Helper()
				request, err := http.NewRequest(http.MethodPost, tc.url, strings.NewReader(initializeOfSize(size)))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Accept", "application/json, text/event-stream")
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatalf("post %d bytes: %v", size, err)
				}
				defer response.Body.Close()
				head, _ := io.ReadAll(io.LimitReader(response.Body, 200))
				return response.StatusCode, string(head)
			}

			if status, body := post(1 << 20); status != tc.accepted {
				t.Errorf("1 MiB body: status %d %q, want %d", status, body, tc.accepted)
			}
			status, body := post(maxRequestBody + 1024)
			if status != http.StatusRequestEntityTooLarge {
				t.Errorf("body over the limit: status %d %q, want 413", status, body)
			}
		})
	}
}
