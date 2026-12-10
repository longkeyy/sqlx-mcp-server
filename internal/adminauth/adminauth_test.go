package adminauth

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// configuredToken returns a random token long enough to be accepted.
func configuredToken() string {
	return "cfg-" + rand.Text()
}

func TestLoadPrefersTheConfiguredToken(t *testing.T) {
	dir := t.TempDir()
	stored := "file-" + rand.Text()
	writeTokenFile(t, dir, stored+"\n", 0o600)
	configured := configuredToken()

	guard, err := Load(configured, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if guard.Source() != FromConfig || guard.Path() != "" {
		t.Fatalf("source = %v, path = %q; want the configured token", guard.Source(), guard.Path())
	}
	if !guard.Valid(configured) {
		t.Fatal("the configured token was rejected")
	}
	if guard.Valid(stored) {
		t.Fatal("the token file was accepted although a token is configured")
	}
}

func TestLoadDoesNotCreateAFileForAConfiguredToken(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(configuredToken(), dir); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatalf("a token file was written for a configured token: %v", err)
	}
}

func TestLoadRejectsAShortConfiguredToken(t *testing.T) {
	short := strings.Repeat("x", MinTokenLength-1)
	for _, token := range []string{short, "  " + short + "  "} {
		if _, err := Load(token, t.TempDir()); err == nil {
			t.Fatalf("Load(%q) accepted a token shorter than %d characters", token, MinTokenLength)
		}
	}
	if _, err := Load(strings.Repeat("x", MinTokenLength), t.TempDir()); err != nil {
		t.Fatalf("a token of exactly %d characters was rejected: %v", MinTokenLength, err)
	}
}

func TestCheckTokenAppliesTheLengthRule(t *testing.T) {
	short := strings.Repeat("x", MinTokenLength-1)
	for _, token := range []string{"", short, "  " + short + "  "} {
		if err := CheckToken(token); err == nil {
			t.Fatalf("CheckToken(%q) accepted a token shorter than %d characters", token, MinTokenLength)
		}
	}
	if err := CheckToken(" " + strings.Repeat("x", MinTokenLength) + "\n"); err != nil {
		t.Fatalf("a token of exactly %d characters was rejected: %v", MinTokenLength, err)
	}
}

// Browsers send header values as Latin-1 bytes and refuse other characters,
// so a token outside visible ASCII could never sign in to the UI. Counting
// ASCII also makes the length rule count characters, not bytes.
func TestCheckTokenAcceptsOnlyVisibleASCII(t *testing.T) {
	long := strings.Repeat("x", MinTokenLength)
	for name, token := range map[string]string{
		"multibyte":        "密码密码密码", // 18 bytes, 6 characters
		"latin-1":          "pässwörd-sehr-lang-12",
		"zero-width space": long + "\u200b",
		"inner space":      "inner space-" + long,
		"inner tab":        "inner\ttab-" + long,
		"control":          long + "\x7f",
	} {
		if err := CheckToken(token); err == nil {
			t.Errorf("CheckToken accepted a token with a %s", name)
		}
	}
	if err := CheckToken("!~" + long); err != nil {
		t.Fatalf("a visible ASCII token was rejected: %v", err)
	}
}

func TestLoadRejectsTokensOutsideVisibleASCII(t *testing.T) {
	token := "pässwörd-sehr-lang-12"
	if _, err := Load(token, t.TempDir()); err == nil {
		t.Fatal("Load accepted a configured token outside visible ASCII")
	}
	dir := t.TempDir()
	writeTokenFile(t, dir, token+"\n", 0o600)
	_, err := Load("", dir)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, FileName)) {
		t.Fatalf("Load with a token file outside visible ASCII: %v; want an error naming the file", err)
	}
}

func TestLoadGeneratesAPrivateTokenFile(t *testing.T) {
	dir := t.TempDir()
	guard, err := Load("", dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	path := filepath.Join(dir, FileName)
	if guard.Source() != Generated || guard.Path() != path {
		t.Fatalf("source = %v, path = %q; want a generated %s", guard.Source(), guard.Path(), path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("token file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file mode = %v, want 0600", perm)
	}
	token := readToken(t, path)
	if !strings.HasPrefix(token, tokenPrefix) || len(token) < MinTokenLength {
		t.Fatalf("generated token %q has no %q prefix or is too short", token, tokenPrefix)
	}
	if !guard.Valid(token) {
		t.Fatal("the generated token was rejected")
	}
}

func TestLoadReusesTheTokenFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load("", dir); err != nil {
		t.Fatalf("first Load: %v", err)
	}
	token := readToken(t, filepath.Join(dir, FileName))

	guard, err := Load("", dir)
	if err != nil {
		t.Fatalf("second Load: %v", err)
	}
	if guard.Source() != FromFile {
		t.Fatalf("source = %v, want the existing file", guard.Source())
	}
	if !guard.Valid(token) {
		t.Fatal("the token from the first start was rejected after a restart")
	}
	if got := readToken(t, filepath.Join(dir, FileName)); got != token {
		t.Fatal("the token file was rewritten on restart")
	}
}

func TestLoadAcceptsAnEditedTokenFile(t *testing.T) {
	dir := t.TempDir()
	token := "my-own-" + rand.Text()
	writeTokenFile(t, dir, "  "+token+"\r\n", 0o600)

	guard, err := Load("", dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !guard.Valid(token) {
		t.Fatal("a token written by hand, with surrounding whitespace, was rejected")
	}
}

func TestLoadFailsClosedOnABadTokenFile(t *testing.T) {
	for name, content := range map[string]string{
		"empty":      "",
		"whitespace": " \n\t\n",
		"short":      strings.Repeat("x", MinTokenLength-1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTokenFile(t, dir, content, 0o600)
			if _, err := Load("", dir); err == nil {
				t.Fatal("Load accepted an unusable token file")
			}
			// The file is left for the operator to fix or delete; it is never
			// replaced behind their back.
			got, err := os.ReadFile(filepath.Join(dir, FileName))
			if err != nil || string(got) != content {
				t.Fatalf("the token file changed: %q, %v", got, err)
			}
		})
	}
}

func TestLoadFailsWhenTheTokenFileCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dir); err == nil {
		t.Fatal("Load succeeded although the token path is a directory")
	}
}

func TestLoadFailsWhenTheTokenFileCannotBeCreated(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := Load("", dir); err == nil {
		t.Fatal("Load succeeded although the token file could not be written")
	}
}

func TestLoadTightensTokenFilePermissions(t *testing.T) {
	dir := t.TempDir()
	writeTokenFile(t, dir, "file-"+rand.Text(), 0o644)
	if _, err := Load("", dir); err != nil {
		t.Fatalf("Load: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file mode = %v, want 0600", perm)
	}
}

// Only group and other permissions are removed: a stricter mode is kept, and
// a file that is already private is not touched.
func TestLoadNeverWidensTheTokenFileMode(t *testing.T) {
	for _, tc := range []struct{ mode, want os.FileMode }{
		{0o400, 0o400},
		{0o600, 0o600},
		{0o444, 0o400},
		{0o640, 0o600},
		{0o664, 0o600},
	} {
		dir := t.TempDir()
		writeTokenFile(t, dir, "file-"+rand.Text(), tc.mode)
		if _, err := Load("", dir); err != nil {
			t.Fatalf("mode %v: Load: %v", tc.mode, err)
		}
		info, err := os.Stat(filepath.Join(dir, FileName))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != tc.want {
			t.Fatalf("mode %v became %v, want %v", tc.mode, perm, tc.want)
		}
	}
}

func TestCreateTokenFileNeverReplacesAFile(t *testing.T) {
	dir := t.TempDir()
	existing := "other-" + rand.Text()
	writeTokenFile(t, dir, existing+"\n", 0o600)
	path := filepath.Join(dir, FileName)
	if _, err := createTokenFile(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("createTokenFile over an existing file: %v; want fs.ErrExist", err)
	}
	if got := readToken(t, path); got != existing {
		t.Fatalf("the existing token file was replaced with %q", got)
	}
}

// raceCreate makes the next token file creation find a file that another
// server created first, by running before on the path just before it.
func raceCreate(t *testing.T, before func(path string)) {
	t.Helper()
	create := createFile
	t.Cleanup(func() { createFile = create })
	createFile = func(path string) (string, error) {
		before(path)
		return create(path)
	}
}

func TestLoadUsesATokenFileAnotherServerCreatedFirst(t *testing.T) {
	dir := t.TempDir()
	other := "other-server-" + rand.Text()
	raceCreate(t, func(string) { writeTokenFile(t, dir, other+"\n", 0o600) })

	guard, err := Load("", dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if guard.Source() != FromFile || !guard.Valid(other) {
		t.Fatalf("source = %v; want the other server's token from the file", guard.Source())
	}
	if got := readToken(t, filepath.Join(dir, FileName)); got != other {
		t.Fatalf("the other server's token file was replaced with %q", got)
	}
}

func TestLoadWaitsForATokenFileAnotherServerIsWriting(t *testing.T) {
	dir := t.TempDir()
	other := "other-server-" + rand.Text()
	var writer sync.WaitGroup
	t.Cleanup(writer.Wait)
	raceCreate(t, func(path string) {
		// The other server has created the file but not written it yet.
		writeTokenFile(t, dir, "", 0o600)
		writer.Go(func() {
			time.Sleep(50 * time.Millisecond)
			_ = os.WriteFile(path, []byte(other+"\n"), 0o600)
		})
	})

	guard, err := Load("", dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !guard.Valid(other) {
		t.Fatal("Load did not wait for the other server's token")
	}
}

func TestLoadStopsWaitingForATokenFileThatStaysEmpty(t *testing.T) {
	wait := newFileWait
	t.Cleanup(func() { newFileWait = wait })
	newFileWait = 100 * time.Millisecond

	dir := t.TempDir()
	raceCreate(t, func(string) { writeTokenFile(t, dir, "", 0o600) })
	start := time.Now()
	if _, err := Load("", dir); err == nil {
		t.Fatal("Load accepted a token file that stayed empty")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Load waited %v for an empty token file", elapsed)
	}
}

func TestLoadRequiresATokenOrADataDirectory(t *testing.T) {
	if _, err := Load("", ""); err == nil {
		t.Fatal("Load succeeded with neither a token nor a data directory")
	}
}

func TestMiddlewareRequiresTheAdminToken(t *testing.T) {
	token := configuredToken()
	guard, err := Load(token, t.TempDir())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	reached := 0
	handler := guard.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		w.WriteHeader(http.StatusNoContent)
	}))

	cases := []struct {
		name          string
		authorization string
		query         string
		wantStatus    int
		wantChallenge string
	}{
		{name: "missing", wantStatus: http.StatusUnauthorized, wantChallenge: `Bearer realm="sql-mcp-admin"`},
		{name: "wrong token", authorization: "Bearer " + configuredToken(), wantStatus: http.StatusUnauthorized, wantChallenge: `Bearer realm="sql-mcp-admin", error="invalid_token"`},
		{name: "other scheme", authorization: "Basic " + token, wantStatus: http.StatusUnauthorized, wantChallenge: `Bearer realm="sql-mcp-admin"`},
		{name: "query parameter", query: "?token=" + token, wantStatus: http.StatusUnauthorized, wantChallenge: `Bearer realm="sql-mcp-admin"`},
		{name: "bearer", authorization: "Bearer " + token, wantStatus: http.StatusNoContent},
		{name: "lowercase scheme", authorization: "bearer  " + token + " ", wantStatus: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := reached
			req := httptest.NewRequest(http.MethodGet, "/api/tokens"+tc.query, nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantStatus != http.StatusUnauthorized {
				if reached != before+1 {
					t.Fatal("an accepted request did not reach the handler")
				}
				return
			}
			if reached != before {
				t.Fatal("a rejected request reached the handler")
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != tc.wantChallenge {
				t.Fatalf("WWW-Authenticate = %q, want %q", got, tc.wantChallenge)
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
				t.Fatalf("401 body is not a JSON error: %q (%v)", rec.Body.String(), err)
			}
			if strings.Contains(rec.Body.String(), token) {
				t.Fatal("the 401 body echoes the admin token")
			}
		})
	}
}

func writeTokenFile(t *testing.T, dir, content string, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

func readToken(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	return strings.TrimSpace(string(content))
}

func TestSourceNamesItsOrigin(t *testing.T) {
	for source, want := range map[Source]string{
		FromConfig: "configuration",
		FromFile:   "token file",
		Generated:  "generated token file",
		Source(9):  "Source(9)",
	} {
		if got := source.String(); got != want {
			t.Fatalf("Source(%d).String() = %q, want %q", int(source), got, want)
		}
	}
}
