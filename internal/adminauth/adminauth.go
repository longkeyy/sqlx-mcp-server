// Package adminauth protects the management API.
//
// Two credentials open it, each sent as "Authorization: Bearer": ADMIN_TOKEN,
// when one is configured, for scripts and containers; and a session token,
// which a sign-in with the admin password hands out. Neither is an MCP
// credential, and an MCP token from internal/tokens never opens the management
// API.
//
// The password is chosen in the management UI by the first visitor and kept as
// an argon2id hash in the data directory. Nothing is generated or written
// before that. Guard holds the rules, Register mounts the routes that set it
// and sign in.
package adminauth

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	// MinTokenLength is the shortest ADMIN_TOKEN accepted, after surrounding
	// whitespace is removed.
	MinTokenLength = 16

	authChallenge = `Bearer realm="sql-mcp-admin"`
)

// CheckToken reports whether token, ignoring surrounding whitespace, can be
// the admin token: at least MinTokenLength characters, all visible ASCII.
// Configuration uses it to refuse a token before anything starts.
func CheckToken(token string) error {
	return checkToken(strings.TrimSpace(token))
}

// errInvalidToken marks a token that breaks the rules in checkToken.
var errInvalidToken = errors.New("invalid admin token")

// checkToken applies the token rules. Browsers send header values as Latin-1
// bytes and refuse other characters, so a token outside visible ASCII could
// never be used from the UI; with ASCII only, the length counts characters.
func checkToken(token string) error {
	if len(token) < MinTokenLength {
		return fmt.Errorf("%w: the token must be at least %d characters", errInvalidToken, MinTokenLength)
	}
	for i := 0; i < len(token); i++ {
		if token[i] < '!' || token[i] > '~' {
			return fmt.Errorf("%w: the token may contain only visible ASCII characters, without spaces", errInvalidToken)
		}
	}
	return nil
}

// bearerToken parses an RFC 6750 Authorization header; the scheme is
// case-insensitive.
func bearerToken(header string) (string, bool) {
	scheme, value, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, value != ""
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
