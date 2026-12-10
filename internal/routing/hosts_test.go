package routing

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// hostProbe is one way into the router. Each is answered with something other
// than 403 whenever the request's Host header is acceptable.
type hostProbe struct {
	name   string
	method string
	path   string
	body   string
}

const hostProbeInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"hosts","version":"1"}}}`

var hostProbes = []hostProbe{
	{"unified streamable", http.MethodPost, "/mcp", hostProbeInitialize},
	{"fixed streamable", http.MethodPost, "/db/alpha/mcp", hostProbeInitialize},
	{"unified sse", http.MethodGet, "/sse", ""},
	{"fixed sse", http.MethodGet, "/db/alpha/sse", ""},
	{"unified message", http.MethodPost, "/message?sessionId=none", `{}`},
	{"fixed message", http.MethodPost, "/db/alpha/message?sessionId=none", `{}`},
}

// hostAnswer sends the probe to the harness's loopback listener with host as
// the Host header and reports the status and the start of the body.
func hostAnswer(t *testing.T, h *harness, probe hostProbe, host string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, probe.method, h.base+probe.path, strings.NewReader(probe.body))
	if err != nil {
		t.Fatalf("%s: build request: %v", probe.name, err)
	}
	request.Host = host
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s: Host %q: %v", probe.name, host, err)
	}
	// An event stream never ends on its own, so its status is all there is to
	// read; the cancel drops the connection.
	var head []byte
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		head, _ = io.ReadAll(io.LimitReader(response.Body, 256))
	}
	cancel()
	response.Body.Close()
	return response.StatusCode, string(head)
}

func hostHarness(t *testing.T, options ...Option) *harness {
	t.Helper()
	registry := newMemRegistry()
	registry.put("alpha", markerFixture(t, "alpha"))
	return newHarness(t, registry, options...)
}

func TestHostHeaderOnALoopbackConnection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options []Option
		host    string
		allowed bool
	}{
		// mcp-go's own protection stays in force without a list: the listener is
		// on loopback, so a Host that names anything else is a rebound domain.
		{"default refuses a foreign host", nil, "evil.example", false},
		{"default refuses a foreign host with a port", nil, "evil.example:8088", false},
		{"default accepts localhost", nil, "localhost:8088", true},
		{"default accepts an IPv4 loopback", nil, "127.0.0.1:8088", true},
		{"default accepts an IPv6 loopback", nil, "[::1]:8088", true},
		{"an empty list is the default", []Option{WithAllowedHosts(nil)}, "evil.example", false},

		{"a listed host is accepted", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "mcp.example.com", true},
		{"a listed host is accepted on any port", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "mcp.example.com:8443", true},
		{"the case of the Host is ignored", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "MCP.Example.COM", true},
		{"the case of the entry is ignored", []Option{WithAllowedHosts([]string{"MCP.Example.COM"})}, "mcp.example.com", true},
		{"an unlisted host is refused", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "evil.example", false},
		{"a suffix of a listed host is refused", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "evil-mcp.example.com", false},
		{"a listed host as a prefix is refused", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "mcp.example.com.evil.example", false},
		{"loopback stays accepted next to a list", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "localhost:8088", true},
		{"IPv6 loopback stays accepted next to a list", []Option{WithAllowedHosts([]string{"mcp.example.com"})}, "[::1]:8088", true},

		{"an entry with a port matches that port", []Option{WithAllowedHosts([]string{"mcp.example.com:8088"})}, "mcp.example.com:8088", true},
		{"an entry with a port refuses another port", []Option{WithAllowedHosts([]string{"mcp.example.com:8088"})}, "mcp.example.com:9999", false},
		{"an entry with a port refuses a bare host", []Option{WithAllowedHosts([]string{"mcp.example.com:8088"})}, "mcp.example.com", false},
		{"an IP entry matches by address", []Option{WithAllowedHosts([]string{"10.1.2.3"})}, "10.1.2.3:8088", true},
		{"an IPv6 entry matches by address", []Option{WithAllowedHosts([]string{"[2001:db8::1]:8088"})}, "[2001:0db8:0:0:0:0:0:1]:8088", true},
		{"several entries", []Option{WithAllowedHosts([]string{"a.example", "b.example"})}, "b.example", true},
		{"blank entries allow nothing", []Option{WithAllowedHosts([]string{"", "  "})}, "evil.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := hostHarness(t, tc.options...)
			for _, probe := range hostProbes {
				status, body := hostAnswer(t, h, probe, tc.host)
				switch {
				case tc.allowed && status == http.StatusForbidden:
					t.Errorf("%s: Host %q was refused: %d %q", probe.name, tc.host, status, body)
				case !tc.allowed && status != http.StatusForbidden:
					t.Errorf("%s: Host %q was served: %d %q", probe.name, tc.host, status, body)
				case !tc.allowed && !strings.Contains(body, "invalid Host header"):
					t.Errorf("%s: the refusal should say why, got %d %q", probe.name, status, body)
				}
			}
		})
	}
}

// An accepted Host reaches the MCP handlers: the answer is not merely "not
// 403". A message post to an unknown session is an error whatever the Host, so
// those probes are left out.
func TestAnAllowedHostReachesTheHandlers(t *testing.T) {
	h := hostHarness(t, WithAllowedHosts([]string{"mcp.example.com"}))
	for _, probe := range hostProbes {
		if strings.HasSuffix(probe.name, "message") {
			continue
		}
		if status, body := hostAnswer(t, h, probe, "mcp.example.com"); status != http.StatusOK {
			t.Errorf("%s: want 200, got %d %q", probe.name, status, body)
		}
	}
}

func TestWithAllowedHostsDropsBlankEntries(t *testing.T) {
	entries := []string{" mcp.example.com ", "", "  ", "Other.example:8088"}
	router, err := New(newMemRegistry(), WithAllowedHosts(entries))
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()
	if got, want := strings.Join(router.allowedHosts, "|"), "mcp.example.com|Other.example:8088"; got != want {
		t.Fatalf("allowed hosts = %q, want %q", got, want)
	}

	entries[0] = "changed.example"
	if router.allowedHosts[0] != "mcp.example.com" {
		t.Fatal("the router should keep its own copy of the list")
	}

	none, err := New(newMemRegistry(), WithAllowedHosts([]string{"", " "}))
	if err != nil {
		t.Fatal(err)
	}
	defer none.Close()
	if len(none.allowedHosts) != 0 {
		t.Fatalf("a list of blanks should be no list, got %q", none.allowedHosts)
	}
}
