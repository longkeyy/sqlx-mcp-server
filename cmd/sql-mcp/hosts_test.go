package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// statusWithHost sends one request to the running server with host as the Host
// header; "" keeps the address it was dialed at.
func statusWithHost(t *testing.T, server liveServer, method, path, token, host string, body io.Reader) int {
	t.Helper()
	request, err := http.NewRequest(method, string(server)+path, body)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range mcpHeaders(token) {
		request.Header.Set(key, value)
	}
	if host != "" {
		request.Host = host
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s with Host %q: %v", method, path, host, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// hostStatus posts an initialize request to the unified endpoint.
func hostStatus(t *testing.T, server liveServer, token, host string) int {
	t.Helper()
	return statusWithHost(t, server, http.MethodPost, "/mcp", token, host, initializeBody(t))
}

// TestRunServeAppliesAllowedHosts starts the real command: the flag and the
// variable name the Host headers the MCP routes accept besides loopback names.
func TestRunServeAppliesAllowedHosts(t *testing.T) {
	token := randomToken(t)
	serveArgs := func(extra ...string) []string {
		return append([]string{"serve", "--listen", "127.0.0.1:0", "--dsn", sqliteDSN(t, "hosts-marker"),
			"--auth-token", token, "--data-dir", t.TempDir()}, extra...)
	}

	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"flag", serveArgs("--allowed-hosts", "mcp.example.com, other.example:8088"), nil},
		{"environment", serveArgs(), map[string]string{"ALLOWED_HOSTS": "mcp.example.com,other.example:8088"}},
		{"the flag wins", serveArgs("--allowed-hosts", "mcp.example.com,other.example:8088"), map[string]string{"ALLOWED_HOSTS": "elsewhere.example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, stderr, stop := startServe(t, tc.args, tc.env)
			for host, want := range map[string]int{
				"":                      http.StatusOK,
				"localhost:9999":        http.StatusOK,
				"mcp.example.com":       http.StatusOK,
				"MCP.example.com:8443":  http.StatusOK,
				"other.example:8088":    http.StatusOK,
				"other.example:9999":    http.StatusForbidden,
				"elsewhere.example":     http.StatusForbidden,
				"evil.example":          http.StatusForbidden,
				"mcp.example.com.evil.": http.StatusForbidden,
			} {
				if got := hostStatus(t, server, token, host); got != want {
					t.Errorf("Host %q: status %d, want %d", host, got, want)
				}
			}

			// Only the MCP routes check the Host: probes reach /healthz by
			// whatever address the orchestrator knows.
			if got := statusWithHost(t, server, http.MethodGet, "/healthz", "", "evil.example", nil); got != http.StatusOK {
				t.Errorf("/healthz with a foreign Host: status %d, want 200", got)
			}

			if log := stderr.String(); !strings.Contains(log, "Allowed hosts: mcp.example.com, other.example:8088") {
				t.Errorf("the startup log should list the allowed hosts: %q", log)
			}
			if code := stop(); code != exitOK {
				t.Fatalf("exit code=%d, want %d", code, exitOK)
			}
		})
	}
}

// Without the setting the library's own protection stays: the listener is on
// loopback, so a Host that names anything else is refused.
func TestRunServeKeepsTheDefaultHostProtection(t *testing.T) {
	token := randomToken(t)
	server, stderr, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--dsn", sqliteDSN(t, "hosts-marker"),
		"--auth-token", token, "--data-dir", t.TempDir()}, nil)

	for host, want := range map[string]int{
		"":                http.StatusOK,
		"localhost:9999":  http.StatusOK,
		"mcp.example.com": http.StatusForbidden,
	} {
		if got := hostStatus(t, server, token, host); got != want {
			t.Errorf("Host %q: status %d, want %d", host, got, want)
		}
	}
	if strings.Contains(stderr.String(), "Allowed hosts") {
		t.Errorf("no setting, nothing to log: %q", stderr.String())
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// The token check wraps the router, so a caller without a valid token learns
// nothing about the Host rules: a wrong or missing token is a 401 whatever the
// Host says, and only a caller that holds a token reaches the 403.
func TestRunServeChecksTheTokenBeforeTheHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []string
	}{
		{"default protection", nil},
		{"with an allow-list", []string{"--allowed-hosts", "mcp.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := randomToken(t)
			args := append([]string{"serve", "--listen", "127.0.0.1:0", "--dsn", sqliteDSN(t, "hosts-marker"),
				"--auth-token", token, "--data-dir", t.TempDir()}, tc.extra...)
			server, _, stop := startServe(t, args, nil)

			for _, probe := range []struct {
				name  string
				path  string
				token string // the Authorization header; "" sends none
				host  string
				want  int
			}{
				{"no token, foreign Host", "/mcp", "", "evil.example", http.StatusUnauthorized},
				{"wrong token, foreign Host", "/mcp", "not-the-token", "evil.example", http.StatusUnauthorized},
				{"wrong token, loopback Host", "/mcp", "not-the-token", "", http.StatusUnauthorized},
				{"token, foreign Host", "/mcp", token, "evil.example", http.StatusForbidden},
				{"token, loopback Host", "/mcp", token, "", http.StatusOK},
				{"fixed endpoint: token, loopback Host", "/db/default/mcp", token, "", http.StatusOK},
				{"fixed endpoint: token, foreign Host", "/db/default/mcp", token, "evil.example", http.StatusForbidden},
				{"fixed endpoint: wrong token, foreign Host", "/db/default/mcp", "not-the-token", "evil.example", http.StatusUnauthorized},
				{"path token, foreign Host", "/t/" + token + "/mcp", "", "evil.example", http.StatusForbidden},
				{"wrong path token, foreign Host", "/t/not-the-token/mcp", "", "evil.example", http.StatusUnauthorized},
				{"path token, loopback Host", "/t/" + token + "/mcp", "", "", http.StatusOK},
			} {
				got := statusWithHost(t, server, http.MethodPost, probe.path, probe.token, probe.host, initializeBody(t))
				if got != probe.want {
					t.Errorf("%s: POST %s with Host %q: status %d, want %d", probe.name, probe.path, probe.host, got, probe.want)
				}
			}
			if code := stop(); code != exitOK {
				t.Fatalf("exit code=%d, want %d", code, exitOK)
			}
		})
	}
}
