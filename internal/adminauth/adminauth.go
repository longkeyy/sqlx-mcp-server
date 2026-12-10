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
	"time"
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
// token: a configured token that CheckToken refuses, a token file that is not
// a regular file, cannot be read or holds a token CheckToken refuses, or a
// file that cannot be created.
func Load(configured, dataDir string) (*Guard, error) {
	if token := strings.TrimSpace(configured); token != "" {
		if err := checkToken(token); err != nil {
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

	token, err = createFile(path)
	if errors.Is(err, fs.ErrExist) {
		// Another process created the file between the read and the create.
		if token, err = readNewTokenFile(path); err != nil {
			return nil, err
		}
		return newGuard(token, FromFile, path), nil
	}
	if err != nil {
		return nil, err
	}
	return newGuard(token, Generated, path), nil
}

// CheckToken reports whether token, ignoring surrounding whitespace, can be
// the admin token: at least MinTokenLength characters, all visible ASCII.
// Configuration uses it to refuse a token before anything starts.
func CheckToken(token string) error {
	return checkToken(strings.TrimSpace(token))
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

// readTokenFile returns the token in path. A missing file is reported with an
// error that matches fs.ErrNotExist so the caller can generate one. Group and
// other permissions on the file are removed; its mode is never widened.
func readTokenFile(path string) (string, error) {
	// Check the type first: reading a FIFO would block until a writer appears.
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("admin token: read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("admin token: %s is not a regular file", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("admin token: read %s: %w", path, err)
	}
	token := strings.TrimSpace(string(content))
	if err := checkToken(token); err != nil {
		return "", fmt.Errorf("admin token: %s: %w; fix the file or delete it to generate a new token", path, err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		if err := os.Chmod(path, perm&^0o077); err != nil {
			return "", fmt.Errorf("admin token: %s can be read by other users and its mode cannot be restricted: %w", path, err)
		}
	}
	return token, nil
}

// newFileWait bounds how long Load waits for another process to finish
// writing a token file it has just created.
var newFileWait = time.Second

// readNewTokenFile reads a token file that another process has just created
// and may still be writing.
func readNewTokenFile(path string) (string, error) {
	deadline := time.Now().Add(newFileWait)
	for {
		token, err := readTokenFile(path)
		if err == nil || !errors.Is(err, errInvalidToken) || time.Now().After(deadline) {
			return token, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// createFile is createTokenFile; tests replace it to simulate another process
// creating the file at the same time.
var createFile = createTokenFile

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
