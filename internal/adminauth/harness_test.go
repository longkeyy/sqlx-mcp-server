package adminauth

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	adminToken    = "admin-token-for-tests-1234"
	mcpToken      = "mcp-token-for-tests-123456"
	goodPassword  = "correct horse battery"
	otherPassword = "another good password"
)

// syncBuffer is a log destination that the tests read while handlers may
// still be writing to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// harness serves the sign-in API the way the management server mounts it: the
// public routes on the outer mux, and the rest of /api behind the guard.
type harness struct {
	t     *testing.T
	dir   string
	guard *pwGuard
	clock *fakeClock
	logs  *syncBuffer
	root  http.Handler
}

// newHarness starts a guard over an empty data directory. configured is the
// ADMIN_TOKEN, or "" for none.
func newHarness(t *testing.T, configured string, opts ...Option) *harness {
	t.Helper()
	return newHarnessIn(t, t.TempDir(), configured, opts...)
}

func newHarnessIn(t *testing.T, dir, configured string, opts ...Option) *harness {
	t.Helper()
	clock := newFakeClock()
	// Not UTC, so that a time that is written without converting it shows.
	clock.In(time.FixedZone("UTC+8", 8*3600))
	logs := &syncBuffer{}
	options := append([]Option{withClock(clock.Now), withCost(cheap), WithLogger(log.New(logs, "", 0))}, opts...)
	guard, err := loadPasswordGuard(configured, dir, options...)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	public := http.NewServeMux()
	api := http.NewServeMux()
	guard.Register(public, api)
	api.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "pong") })
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "unknown API endpoint")
	})
	public.Handle("/api/", guard.Middleware(api))
	return &harness{t: t, dir: dir, guard: guard, clock: clock, logs: logs, root: public}
}

func (h *harness) passwordFile() string { return filepath.Join(h.dir, PasswordFileName) }

type reply struct {
	code   int
	header http.Header
	body   string
}

func (r reply) fields(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatalf("the body %q is not a JSON object: %v", r.body, err)
	}
	return m
}

func (r reply) text(t *testing.T, name string) string {
	t.Helper()
	s, _ := r.fields(t)[name].(string)
	return s
}

func (r reply) errorMessage(t *testing.T) string { return r.text(t, "error") }
func (r reply) token(t *testing.T) string        { return r.text(t, "token") }

type requestOption func(*http.Request)

func bearer(token string) requestOption {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}
func host(h string) requestOption    { return func(r *http.Request) { r.Host = h } }
func from(addr string) requestOption { return func(r *http.Request) { r.RemoteAddr = addr } }
func contentType(v string) requestOption {
	return func(r *http.Request) {
		if v == "" {
			r.Header.Del("Content-Type")
			return
		}
		r.Header.Set("Content-Type", v)
	}
}
func header(k, v string) requestOption { return func(r *http.Request) { r.Header.Set(k, v) } }

// do sends a request through the handler. A POST is JSON, to localhost, from
// 192.0.2.1, unless an option says otherwise.
func (h *harness) do(method, path, body string, options ...requestOption) reply {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "localhost:8088"
	req.RemoteAddr = "192.0.2.1:1234"
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, option := range options {
		option(req)
	}
	rec := httptest.NewRecorder()
	h.root.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		h.t.Fatalf("read the response: %v", err)
	}
	return reply{code: res.StatusCode, header: res.Header, body: string(data)}
}

func pw(password string) string {
	b, _ := json.Marshal(map[string]string{"password": password})
	return string(b)
}

func change(current, next string) string {
	b, _ := json.Marshal(map[string]string{"current": current, "new": next})
	return string(b)
}

// mustSetup sets the password and returns the session it signs in.
func (h *harness) mustSetup(password string) string {
	h.t.Helper()
	rep := h.do(http.MethodPost, setupPath, pw(password))
	if rep.code != http.StatusCreated {
		h.t.Fatalf("setup = %d %s, want 201", rep.code, rep.body)
	}
	return rep.token(h.t)
}

func (h *harness) login(password string, options ...requestOption) reply {
	h.t.Helper()
	return h.do(http.MethodPost, loginPath, pw(password), options...)
}

func (h *harness) mustLogin(password string) string {
	h.t.Helper()
	rep := h.login(password)
	if rep.code != http.StatusOK {
		h.t.Fatalf("login = %d %s, want 200", rep.code, rep.body)
	}
	return rep.token(h.t)
}

// works reports whether token opens a guarded route.
func (h *harness) works(token string) bool {
	h.t.Helper()
	return h.do(http.MethodGet, "/api/ping", "", bearer(token)).code == http.StatusOK
}

// writeHash puts the hash of password in the data directory, as setup does.
func writeHash(t *testing.T, dir, password string) {
	t.Helper()
	phc, err := hashPassword(password, cheap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, PasswordFileName), []byte(phc+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fillSlot makes every derivation that starts while it lasts answer 503: one is
// running and the queue is full. The release function may be called more than
// once. A request that needs no derivation is
// untouched, which is how the tests show a refusal costs no hash.
func fillSlot(t *testing.T, g *pwGuard) (release func()) {
	t.Helper()
	g.kdf.running <- struct{}{}
	g.kdf.mu.Lock()
	g.kdf.waiting = g.kdf.max
	g.kdf.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.kdf.mu.Lock()
			g.kdf.waiting = 0
			g.kdf.mu.Unlock()
			<-g.kdf.running
		})
	}
}

// holdSlot makes derivations queue behind one that never finishes, until
// release is called, which may be more than once.
func holdSlot(t *testing.T, g *pwGuard) (release func()) {
	t.Helper()
	g.kdf.running <- struct{}{}
	var once sync.Once
	return func() { once.Do(func() { <-g.kdf.running }) }
}
