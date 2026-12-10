// Package adminauth protects the management API with one administrator token.
//
// The admin token is separate from the MCP access tokens in internal/tokens:
// an MCP token never opens the management API, and the admin token is not an
// MCP credential. It comes from configuration (ADMIN_TOKEN or --admin-token)
// or, when none is configured, from a file in the data directory that is
// generated on first start. Only its SHA-256 digest is kept in memory.
package adminauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MinTokenLength is the shortest admin token accepted, after surrounding
	// whitespace is removed. Generated tokens are much longer.
	MinTokenLength = 16

	// FileName is the file in the data directory that holds the admin token
	// when none is configured.
	FileName = "admin-token"

	tokenPrefix   = "sqladmin_"
	tokenBytes    = 32
	filePerm      = 0o600
	authChallenge = `Bearer realm="sql-mcp-admin"`
)

// Source reports where the admin token came from, for the startup log.
type Source int

const (
	// FromConfig is a token from ADMIN_TOKEN or --admin-token.
	FromConfig Source = iota
	// FromFile is a token read from an existing token file.
	FromFile
	// Generated is a token written to the token file during this start.
	Generated
)

func (s Source) String() string {
	switch s {
	case FromConfig:
		return "configuration"
	case FromFile:
		return "token file"
	case Generated:
		return "generated token file"
	default:
		return fmt.Sprintf("Source(%d)", int(s))
	}
}

// Guard checks requests against the admin token.
type Guard struct {
	digest [sha256.Size]byte
	source Source
	path   string
}

// Load returns a Guard for the configured token or, when configured is blank,
// for the token stored in dataDir/admin-token. The file is created with mode
// 0600 on first use and reused afterwards; delete it to rotate the token.
//
// Every problem is an error, so the management API never runs without a
// token: a configured token that is too short, a token file that is empty,
// too short or unreadable, or a file that cannot be created.
func Load(configured, dataDir string) (*Guard, error) {
	if token := strings.TrimSpace(configured); token != "" {
		if err := checkLength(token); err != nil {
			return nil, fmt.Errorf("admin token: %w", err)
		}
		return newGuard(token, FromConfig, ""), nil
	}
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("admin token: none is configured and there is no data directory to store one in")
	}

	path := filepath.Join(dataDir, FileName)
	token, err := readTokenFile(path)
	if err == nil {
		return newGuard(token, FromFile, path), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	token, err = createTokenFile(path)
	if errors.Is(err, fs.ErrExist) {
		// Another process created the file between the read and the create.
		if token, err = readTokenFile(path); err != nil {
			return nil, err
		}
		return newGuard(token, FromFile, path), nil
	}
	if err != nil {
		return nil, err
	}
	return newGuard(token, Generated, path), nil
}

// CheckToken reports whether token, ignoring surrounding whitespace, is long
// enough to be the admin token. Configuration uses it to refuse a short token
// before anything starts.
func CheckToken(token string) error {
	return checkLength(strings.TrimSpace(token))
}

// Source reports where the token came from.
func (g *Guard) Source() Source { return g.source }

// Path returns the token file, or "" for a configured token.
func (g *Guard) Path() string { return g.path }

// Valid reports whether token is the admin token. Surrounding whitespace is
// ignored. The comparison runs in constant time over SHA-256 digests.
func (g *Guard) Valid(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], g.digest[:]) == 1
}

// Middleware lets a request through only with "Authorization: Bearer <admin
// token>". Anything else gets 401 with a Bearer challenge and a JSON error.
//
// The token is accepted only in the header. Browsers never attach it on their
// own, so a cross-site page cannot use a signed-in UI session to call the API.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	if next == nil {
		panic("adminauth: Middleware requires a non-nil handler")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, presented := bearerToken(r.Header.Get("Authorization"))
		if presented && g.Valid(token) {
			next.ServeHTTP(w, r)
			return
		}
		challenge, message := authChallenge, "admin token required"
		if presented {
			challenge += `, error="invalid_token"`
			message = "invalid admin token"
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeJSONError(w, http.StatusUnauthorized, message)
	})
}

func newGuard(token string, source Source, path string) *Guard {
	return &Guard{digest: sha256.Sum256([]byte(token)), source: source, path: path}
}

func checkLength(token string) error {
	if len(token) < MinTokenLength {
		return fmt.Errorf("the token must be at least %d characters", MinTokenLength)
	}
	return nil
}

// readTokenFile returns the token in path. A missing file is reported with an
// error that matches fs.ErrNotExist so the caller can generate one.
func readTokenFile(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("admin token: read %s: %w", path, err)
	}
	token := strings.TrimSpace(string(content))
	if err := checkLength(token); err != nil {
		return "", fmt.Errorf("admin token: %s: %w; fix the file or delete it to generate a new token", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("admin token: inspect %s: %w", path, err)
	}
	if info.Mode().Perm() != filePerm {
		if err := os.Chmod(path, filePerm); err != nil {
			return "", fmt.Errorf("admin token: restrict %s to mode 0600: %w", path, err)
		}
	}
	return token, nil
}

// createTokenFile writes a new random token to path, which must not exist yet.
// If path already exists the error matches fs.ErrExist.
func createTokenFile(path string) (string, error) {
	random := make([]byte, tokenBytes)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("admin token: generate: %w", err)
	}
	token := tokenPrefix + hex.EncodeToString(random)

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return "", fmt.Errorf("admin token: create %s: %w", path, err)
	}
	_, writeErr := file.WriteString(token + "\n")
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("admin token: write %s: %w", path, err)
	}
	return token, nil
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
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
