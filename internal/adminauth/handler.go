package adminauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	statusPath   = "/api/admin/status"
	setupPath    = "/api/admin/setup"
	loginPath    = "/api/admin/login"
	logoutPath   = "/api/admin/logout"
	passwordPath = "/api/admin/password"

	// maxBodyBytes bounds a request body. The largest honest one holds two
	// passwords of 256 characters, each written out as \u escapes, which is
	// about 6 KiB.
	maxBodyBytes = 8 << 10

	msgIncorrect = "incorrect password"
	msgFault     = "the stored admin password cannot be used; see the server log"
	msgSave      = "the password could not be saved; see the server log"
)

// Register mounts the routes that sign in.
//
// public is the outer mux, which has no credentials in front of it: it takes
// status, setup and login, each at its exact path and nothing else.
// logout and password need a sign-in, so they go on api, the mux behind
// Middleware. Every other path under /api/admin/ falls to the guard like the
// rest of /api: 401 without credentials, whatever the API answers with them.
func (g *pwGuard) Register(public, api *http.ServeMux) {
	public.HandleFunc(statusPath, g.handleStatus)
	public.HandleFunc(setupPath, g.handleSetup)
	public.HandleFunc(loginPath, g.handleLogin)
	api.HandleFunc(logoutPath, g.handleLogout)
	api.HandleFunc(passwordPath, g.handlePassword)
}

// handleStatus tells the page which form to show: one to set the first
// password, or one to sign in.
func (g *pwGuard) handleStatus(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	snap := g.file.read()
	state := "ready"
	if !g.hasAdmin && snap.state == fileAbsent {
		state = "setup"
	}
	// password is whether a file is there, usable or not: that is what decides
	// whether there is a password to change.
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "password": snap.state != fileAbsent})
}

// handleSetup sets the first password. Whoever asks first sets it, so what is
// checked is only that the request is not a page speaking for the visitor's
// browser (the Host), and that no one else got there first (O_EXCL).
func (g *pwGuard) handleSetup(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	if !allowedHost(r.Host, g.allowedHosts) {
		g.logf("Warning: refused to set the admin password for a request from %s: its Host %.100q is not allowed; "+
			"open the page by localhost or an IP address, or add the name to ALLOWED_HOSTS", remoteHost(r), r.Host)
		writeJSONError(w, http.StatusForbidden,
			"open this page by localhost, an IP address or a name listed in ALLOWED_HOSTS to set the password")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if !g.SetupOpen() {
		g.alreadySet(w)
		return
	}
	if err := CheckPassword(body.Password, g.mcpToken); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	release, err := g.kdf.acquire(r.Context())
	if err != nil {
		g.busy(w)
		return
	}
	defer release()
	phc, err := hashPassword(body.Password, g.cost)
	if err != nil {
		g.serverError(w, err, msgSave)
		return
	}
	content := []byte(phc + "\n")
	if err := g.file.create(content); err != nil {
		if errors.Is(err, fs.ErrExist) {
			g.alreadySet(w)
			return
		}
		g.serverError(w, err, msgSave)
		return
	}
	g.logf("Admin password set by a request from %s", remoteHost(r))
	g.respondSession(w, http.StatusCreated, sha256.Sum256(content))
}

// handleLogin exchanges the password, or ADMIN_TOKEN, for a session. Its order
// is the whole defence: refuse what costs nothing to refuse, then the clients
// that are locked, then ADMIN_TOKEN, which needs no hash, and only then spend
// a key derivation, one at a time.
func (g *pwGuard) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Password == "" {
		writeJSONError(w, http.StatusBadRequest, "the password is required")
		return
	}

	snap := g.file.read()
	if !g.hasAdmin && snap.state == fileAbsent {
		writeJSONError(w, http.StatusConflict, "no password is set yet; open the page to set one")
		return
	}

	key := clientKey(r.RemoteAddr)
	if g.answerIfLocked(w, key) {
		return
	}

	if g.isAdminToken(strings.TrimSpace(body.Password)) {
		g.throttle.succeed(key)
		g.startSession(w, snap, http.StatusOK)
		return
	}
	if snap.state == fileAbsent {
		// Only ADMIN_TOKEN is configured, and this is not it.
		g.refuse(w, key, http.StatusUnauthorized, msgIncorrect)
		return
	}

	phc, err := snap.hash()
	if err != nil {
		g.serverError(w, err, msgFault)
		return
	}
	release := g.takeTurn(w, r, key)
	if release == nil {
		return
	}
	defer release()
	ok, err := verifyPassword(phc, body.Password)
	if err != nil {
		g.serverError(w, err, msgFault)
		return
	}
	if !ok {
		g.refuse(w, key, http.StatusUnauthorized, msgIncorrect)
		return
	}
	g.throttle.succeed(key)
	g.startSession(w, snap, http.StatusOK)
}

// handleLogout ends the session that makes the request. ADMIN_TOKEN is no
// session: it is answered the same and nothing happens.
func (g *pwGuard) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	if token, ok := bearerToken(r.Header.Get("Authorization")); ok {
		g.sessions.revoke(token)
	}
	setPrivateHeaders(w)
	w.WriteHeader(http.StatusNoContent)
}

// handlePassword changes the password of a signed-in administrator, who has to
// give the current one again. The answer to a wrong current password is 403,
// never 401: a client takes a 401 to mean its session has ended.
func (g *pwGuard) handlePassword(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Current == "" {
		writeJSONError(w, http.StatusBadRequest, "the current password is required")
		return
	}
	if err := CheckPassword(body.New, g.mcpToken); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	snap := g.file.read()
	if snap.state == fileAbsent {
		writeJSONError(w, http.StatusConflict, "no password is set, so there is none to change")
		return
	}
	phc, err := snap.hash()
	if err != nil {
		g.serverError(w, err, msgFault)
		return
	}

	key := clientKey(r.RemoteAddr)
	if g.answerIfLocked(w, key) {
		return
	}
	release := g.takeTurn(w, r, key)
	if release == nil {
		return
	}
	defer release()
	ok, err := verifyPassword(phc, body.Current)
	if err != nil {
		g.serverError(w, err, msgFault)
		return
	}
	if !ok {
		g.refuse(w, key, http.StatusForbidden, "the current password is incorrect")
		return
	}
	g.throttle.succeed(key)

	next, err := hashPassword(body.New, g.cost)
	if err != nil {
		g.serverError(w, err, msgSave)
		return
	}
	content := []byte(next + "\n")
	// The file is replaced only if it still holds what the current password was
	// checked against. Someone who changed or reset it in the meantime is not
	// overwritten, and the request that lost has to be made again.
	if err := g.file.replace(snap.data, content); err != nil {
		if errors.Is(err, errChanged) {
			writeJSONError(w, http.StatusConflict, "the password was changed by someone else in the meantime; sign in again")
			return
		}
		g.serverError(w, err, msgSave)
		return
	}
	g.sessions.revokeAll()
	g.logf("Admin password changed by a request from %s", remoteHost(r))
	g.respondSession(w, http.StatusOK, sha256.Sum256(content))
}

// startSession answers a sign-in whose password was accepted, with a session
// under the file as it was read for the check. A file that cannot be read
// cannot back a session.
func (g *pwGuard) startSession(w http.ResponseWriter, snap snapshot, status int) {
	e, ok := snap.epoch()
	if !ok {
		g.serverError(w, snap.err, msgFault)
		return
	}
	g.respondSession(w, status, e)
}

func (g *pwGuard) respondSession(w http.ResponseWriter, status int, e epoch) {
	token, expires := g.sessions.issue(e)
	writeJSON(w, status, map[string]string{"token": token, "expires_at": expires.UTC().Format(time.RFC3339)})
}

// refuse answers a password that did not match. It counts against the client,
// and the log says when that begins a lock.
func (g *pwGuard) refuse(w http.ResponseWriter, key string, status int, message string) {
	if lock := g.throttle.fail(key); lock > 0 {
		g.logf("Warning: admin sign-ins from %s are locked for %s after repeated failed attempts", key, lock)
	}
	writeJSONError(w, status, message)
}

// answerIfLocked answers 429 and returns true when the client has to wait.
// Nothing was checked, so nothing is counted and the lock is not extended.
func (g *pwGuard) answerIfLocked(w http.ResponseWriter, key string) bool {
	wait := g.throttle.wait(key)
	if wait <= 0 {
		return false
	}
	seconds := retrySeconds(wait)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusTooManyRequests, map[string]any{
		"error":       "too many failed attempts; try again later",
		"retry_after": seconds,
	})
	return true
}

// takeTurn waits for the one place where a password is hashed and returns the
// function that gives it up. It answers the request and returns nil when the
// queue is full, or when the client has been locked in the meantime: a burst of
// guesses sent together passes the first check together, and without the
// second one every one of them would be checked.
func (g *pwGuard) takeTurn(w http.ResponseWriter, r *http.Request, key string) (release func()) {
	release, err := g.kdf.acquire(r.Context())
	if err != nil {
		g.busy(w)
		return nil
	}
	if g.answerIfLocked(w, key) {
		release()
		return nil
	}
	return release
}

// busy answers a request that was turned away because passwords are being
// checked for other requests already. It was no attempt at a password.
func (g *pwGuard) busy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeJSONError(w, http.StatusServiceUnavailable, "the server is busy checking passwords; try again in a moment")
}

func (g *pwGuard) alreadySet(w http.ResponseWriter) {
	writeJSONError(w, http.StatusConflict, "an admin password or ADMIN_TOKEN is already set; sign in instead")
}

// serverError answers 500 with a message that says nothing about the file, and
// puts the reason, which does, in the log.
func (g *pwGuard) serverError(w http.ResponseWriter, err error, message string) {
	if errors.Is(err, errBadHash) {
		err = fmt.Errorf("admin password: %s: %w", g.file.path, err)
	}
	g.logf("Warning: %v", err)
	writeJSONError(w, http.StatusInternalServerError, message)
}

// retrySeconds is a positive wait in whole seconds, rounded up, for a
// Retry-After header.
func retrySeconds(wait time.Duration) int {
	return int((wait + time.Second - 1) / time.Second)
}

// remoteHost is the address a request came from, for the log.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// allowMethod answers 405 with an Allow header unless the request has the
// method.
func allowMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	return false
}

// decodeJSON reads the request body into dst, and answers the request itself
// when it cannot: 415 unless the body is declared as JSON, 413 when it is
// longer than maxBodyBytes, and 400 for anything that is not exactly one JSON
// object with fields dst knows. The 400 never says where the JSON went wrong.
//
// Only application/json is accepted. The other types a page can send across
// sites without a preflight (text/plain, forms) are refused, so that a request
// from another origin has to ask first, and the answer to that is no.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !isJSONContentType(r.Header.Values("Content-Type")) {
		writeJSONError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	// The body is read whole before it is looked at, so that one longer than
	// the limit is a 413 whatever it starts with.
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		}
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// isJSONContentType accepts one Content-Type header that says application/json,
// with a charset of UTF-8 or none. Not +json types, and no other parameter.
func isJSONContentType(values []string) bool {
	if len(values) != 1 {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(values[0])
	if err != nil || mediaType != "application/json" {
		return false
	}
	for name, value := range params {
		if name != "charset" || !strings.EqualFold(value, "utf-8") {
			return false
		}
	}
	return true
}

// setPrivateHeaders keeps an answer out of caches and in the type it says.
// None of these routes carries Access-Control headers: they are not for pages
// of other origins.
func setPrivateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	setPrivateHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
