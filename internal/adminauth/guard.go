package adminauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Guard protects the management API with sessions that a sign-in with the
// admin password starts, and with the static ADMIN_TOKEN. One Guard serves a
// process.
//
// Two credentials open the guarded routes, both as "Authorization: Bearer":
//   - ADMIN_TOKEN, when one is configured, for scripts and containers;
//   - a session token, which POST /api/admin/setup, /login and /password hand
//     out in exchange for the password.
//
// The password is kept as an argon2id hash in the data directory. A session is
// valid while that file still holds what it held at sign-in, so changing or
// removing the file, from this process or any other, ends every session.
type Guard struct {
	adminDigest [sha256.Size]byte
	hasAdmin    bool

	file     *passwordFile
	sessions *sessionStore
	throttle *throttle
	kdf      *slot

	allowedHosts []string
	mcpToken     string
	logger       *log.Logger
	now          func() time.Time
	cost         cost
}

// Option adjusts a guard as it is loaded.
type Option func(*Guard)

// WithLogger sets where the guard reports what happens to the password: that
// it was set or changed, the sign-ins it refused, and a password file it cannot
// use. The default is the standard logger. Passwords, tokens and hashes never
// appear in it.
func WithLogger(logger *log.Logger) Option {
	return func(g *Guard) {
		if logger != nil {
			g.logger = logger
		}
	}
}

// WithAllowedHosts lists the names, besides localhost and IP addresses, that a
// request to set the first password may be addressed to. It is the setting
// that the MCP routes read as ALLOWED_HOSTS, so one list covers both.
func WithAllowedHosts(hosts []string) Option {
	return func(g *Guard) { g.allowedHosts = slices.Clone(hosts) }
}

// WithMCPToken names the access token of the MCP routes, which is not
// accepted as a password. CheckPassword reads it without the blanks around it.
func WithMCPToken(token string) Option {
	return func(g *Guard) { g.mcpToken = token }
}

func withClock(now func() time.Time) Option {
	return func(g *Guard) { g.now = now }
}

func withCost(c cost) Option {
	return func(g *Guard) { g.cost = c }
}

// Load returns a guard for the configured admin token, which may be blank, and
// the password file in dataDir. With no token there must be a directory to keep
// the password in, or nobody could ever sign in.
//
// The password file is read when a request needs it, so a password set or reset
// by another process takes effect at once, and Load creates nothing. It reads
// the file once, to refuse a password that is the MCP token (see WithMCPToken).
func Load(configured, dataDir string, opts ...Option) (*Guard, error) {
	g := &Guard{logger: log.Default(), now: time.Now, cost: defaultCost, file: &passwordFile{}}
	if token := strings.TrimSpace(configured); token != "" {
		if err := checkToken(token); err != nil {
			return nil, fmt.Errorf("admin token: %w", err)
		}
		g.adminDigest, g.hasAdmin = sha256.Sum256([]byte(token)), true
	}
	if strings.TrimSpace(dataDir) != "" {
		g.file.path = filepath.Join(dataDir, PasswordFileName)
	} else if !g.hasAdmin {
		return nil, errors.New("admin password: no ADMIN_TOKEN is configured and there is no data directory to keep a password in")
	}

	for _, opt := range opts {
		opt(g)
	}
	if err := g.refuseMCPTokenAsPassword(); err != nil {
		return nil, err
	}
	g.sessions = newSessionStore(g.now, sessionTTL, maxSessions)
	g.throttle = newThrottle(g.now, maxClients)
	g.kdf = newSlot(maxQueued)
	return g, nil
}

// refuseMCPTokenAsPassword returns an error when the stored password is the MCP
// token. CheckPassword keeps such a password from being chosen, but AUTH_TOKEN
// can be set to the password afterwards, and every MCP client would then be able
// to sign in to the management UI. A file that cannot be checked is not this
// error: Password reports it.
func (g *Guard) refuseMCPTokenAsPassword() error {
	token := strings.TrimSpace(g.mcpToken)
	if token == "" {
		return nil
	}
	phc, err := g.file.read().hash()
	if err != nil {
		return nil
	}
	if same, err := verifyPassword(phc, token); err != nil || !same {
		return nil
	}
	return fmt.Errorf("admin password: the password stored in %s is AUTH_TOKEN, the access token of the MCP routes, "+
		"so every MCP client could sign in to the management UI; change AUTH_TOKEN, or choose another password with: "+
		"sql-mcp admin reset-password --password-stdin --data-dir %q", g.file.path, filepath.Dir(g.file.path))
}

// HasAdminToken reports whether ADMIN_TOKEN is configured.
func (g *Guard) HasAdminToken() bool { return g.hasAdmin }

// PasswordPath is the file that holds the hash of the password, or "" when there
// is no data directory.
func (g *Guard) PasswordPath() string { return g.file.path }

// PasswordState says what the password file holds.
type PasswordState int

const (
	// PasswordNone: there is no file. Without ADMIN_TOKEN the first visitor to
	// the management UI chooses the password.
	PasswordNone PasswordState = iota
	// PasswordSet: the file holds a hash that can be checked.
	PasswordSet
	// PasswordUnusable: something is at the path that cannot be used as the
	// password hash, a damaged file or a directory. Signing in with a password
	// is refused until it is fixed or removed; setup stays closed.
	PasswordUnusable
)

// Password reports what the password file holds now. For PasswordUnusable the
// error says why, naming the file.
func (g *Guard) Password() (PasswordState, error) {
	snap := g.file.read()
	if snap.state == fileAbsent {
		return PasswordNone, nil
	}
	phc, err := snap.hash()
	if err == nil {
		_, err = parseHash(phc)
	}
	if err == nil {
		return PasswordSet, nil
	}
	if snap.state == fileFound {
		// An unusable path already names itself; what is wrong with the content
		// of a file does not.
		err = fmt.Errorf("admin password: %s: %w", g.file.path, err)
	}
	return PasswordUnusable, err
}

// SetupOpen reports whether the first visitor may set the password: there is
// no ADMIN_TOKEN and no password file. Anything at the path of the file closes
// it, a damaged file or a directory included, because opening it then would
// hand the server to whoever arrives first.
func (g *Guard) SetupOpen() bool {
	return !g.hasAdmin && g.file.read().state == fileAbsent
}

// isAdminToken reports whether token is the configured ADMIN_TOKEN. The
// comparison runs in constant time over SHA-256 digests.
func (g *Guard) isAdminToken(token string) bool {
	if !g.hasAdmin || token == "" {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], g.adminDigest[:]) == 1
}

// validSession reports whether token is a live session issued under the
// password file as it is now.
func (g *Guard) validSession(token string) bool {
	issued, ok := g.sessions.lookup(token)
	if !ok {
		return false
	}
	current, ok := g.file.read().epoch()
	return ok && current == issued
}

// Middleware lets a request through only with "Authorization: Bearer <token>",
// the token being ADMIN_TOKEN or a session. Anything else gets 401 with a
// Bearer challenge and a JSON error.
//
// The token is accepted only in the header. Browsers never attach it on their
// own, so a cross-site page cannot use a signed-in UI session to call the API.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	if next == nil {
		panic("adminauth: Middleware requires a non-nil handler")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, presented := bearerToken(r.Header.Get("Authorization"))
		if presented && (g.isAdminToken(token) || g.validSession(token)) {
			next.ServeHTTP(w, r)
			return
		}
		challenge, message := authChallenge, "authentication required"
		if presented {
			challenge += `, error="invalid_token"`
			message = "invalid or expired credentials"
		}
		w.Header().Set("WWW-Authenticate", challenge)
		writeJSONError(w, http.StatusUnauthorized, message)
	})
}

func (g *Guard) logf(format string, args ...any) {
	g.logger.Printf(format, args...)
}
