package adminauth

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"
)

func TestAllowedHost(t *testing.T) {
	for _, tc := range []struct {
		host    string
		allowed []string
		want    bool
	}{
		// Names of this machine.
		{"localhost", nil, true},
		{"localhost:8088", nil, true},
		{"LocalHost:8088", nil, true},
		// Any IP address: a page cannot make a browser send one for a name
		// it controls, so it is no rebinding.
		{"127.0.0.1", nil, true},
		{"127.0.0.1:8088", nil, true},
		{"[::1]:8088", nil, true},
		{"::1", nil, true},
		{"192.168.1.5:8088", nil, true},
		{"10.0.0.1", nil, true},
		{"[2001:db8::1]:8088", nil, true},
		{"[2001:db8::1]", nil, true},
		// Any other name is what rebinding is made of.
		{"", nil, false},
		{"example.com", nil, false},
		{"evil.example:8088", nil, false},
		{"localhost.", nil, false},
		{"localhost.evil.example", nil, false},
		{"127.0.0.1.evil.example", nil, false},
		{"evil.localhost", nil, false},
		{"evil@127.0.0.1", nil, false},
		{"127.0.0.1@evil.example", nil, false},
		{"0x7f.1", nil, false},
		{"2130706433", nil, false},
		{" ", nil, false},
		// Names the operator lists.
		{"nas.lan", []string{"nas.lan"}, true},
		{"NAS.LAN:8088", []string{"nas.lan"}, true},
		{"nas.lan", []string{"NAS.lan:8088"}, false},
		{"nas.lan:8088", []string{"NAS.lan:8088"}, true},
		{"nas.lan:8089", []string{"nas.lan:8088"}, false},
		{"nas.lan", []string{"nas.lan:443"}, true},
		{"nas.lan", []string{"nas.lan:80"}, true},
		{"other.lan", []string{"nas.lan"}, false},
		{"nas.lan.evil.example", []string{"nas.lan"}, false},
		{"evil.example", []string{"", "  ", "nas.lan"}, false},
		{"", []string{"", "  ", ":80"}, false},
		// An address needs no entry, and an entry for one changes nothing.
		{"192.168.1.5:8088", []string{"nas.lan"}, true},
		{"[fe80::1]", []string{"FE80:0:0::1"}, true},
	} {
		if got := allowedHost(tc.host, tc.allowed); got != tc.want {
			t.Errorf("allowedHost(%q, %q) = %v, want %v", tc.host, tc.allowed, got, tc.want)
		}
	}
}

// The management API is reached by the same names as the MCP routes, so the
// rule for setup is the one mcp-go applies to them, with one difference: an IP
// address is allowed whoever's it is. The test runs the real mcp-go handler
// and compares, so a change in how mcp-go reads a Host header cannot make
// the two drift apart unseen.
func TestAllowedHostAgreesWithMCPGo(t *testing.T) {
	hosts := []string{
		"", "localhost", "LOCALHOST", "localhost:8088", "localhost.", "evil.localhost", "x.localhost:80",
		"127.0.0.1", "127.0.0.1:8088", "127.1.2.3", "[::1]", "[::1]:8088", "::1", "[::ffff:127.0.0.1]:80",
		"10.1.2.3", "10.1.2.3:8088", "192.168.0.10", "[2001:db8::1]", "[2001:db8::1]:8088", "[fe80::1]", "[FE80:0:0::1]:9",
		"example.com", "Example.COM", "example.com:80", "example.com:443", "example.com:9090", "example.com:",
		"mcp.example.com", "mcp.example.com:9090", "mcp.example.com:9091", "evil.example", "evil.example:8088",
		"nas.lan", "nas.lan:8088", "NAS.LAN", "nas.lan.evil.example", "evil@127.0.0.1", "127.0.0.1.evil.example",
		"[", "]", "[]", ":", ":80", "a b", "0x7f.1",
		// Brackets and blanks a browser never sends, which both sides must
		// read the same way.
		"[localhost]", "[nas.lan]", "[example.com]:80", " nas.lan", "nas.lan ", " localhost", " 127.0.0.1",
	}
	lists := [][]string{
		nil,
		{"example.com"},
		{"example.com:443"},
		{"example.com:80", "mcp.example.com:9090"},
		{"MCP.example.com", "nas.lan:8088"},
		{"[fe80::1]", "10.1.2.3"},
		{"fe80::1:8080"},
		{"localhost", " nas.lan "},
		{"[nas.lan]", "[example.com]:80"},
	}
	for _, allowed := range lists {
		handler := server.NewStreamableHTTPServer(server.NewMCPServer("t", "1"), server.WithAllowedHosts(allowed...))
		for _, host := range hosts {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			// Without a list mcp-go checks only connections to a loopback
			// address; with one it checks them all.
			ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8088}))
			req = req.WithContext(ctx)
			req.Host = host
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			rejectedByMCPGo := rec.Code == http.StatusForbidden

			want := !rejectedByMCPGo || isIPLiteral(host)
			if got := allowedHost(host, allowed); got != want {
				t.Errorf("allowedHost(%q, %q) = %v; mcp-go answers %d, so want %v", host, allowed, got, rec.Code, want)
			}
		}
	}
}

// isIPLiteral says whether a Host header is an IP address, read
// independently of the code under test.
func isIPLiteral(hostHeader string) bool {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	_, err := netip.ParseAddr(host)
	return err == nil
}
