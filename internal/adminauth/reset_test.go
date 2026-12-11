package adminauth

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// names lists what is in dir, so that a test sees a temporary file that was
// left behind as well as one that is missing.
func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

func storedContent(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, PasswordFileName))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestWritePasswordStoresOnlyTheHashInAPrivateFile(t *testing.T) {
	dir := t.TempDir()
	path, err := writePassword(dir, goodPassword, "", cheap)
	if err != nil {
		t.Fatalf("writePassword: %v", err)
	}
	if want := filepath.Join(dir, PasswordFileName); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	content := storedContent(t, dir)
	if strings.Contains(content, goodPassword) {
		t.Fatal("the file holds the password")
	}
	if !strings.HasSuffix(content, "\n") || strings.Count(content, "\n") != 1 {
		t.Fatalf("the file must be one line, got %q", content)
	}
	if ok, err := verifyPassword(strings.TrimSpace(content), goodPassword); err != nil || !ok {
		t.Fatalf("the hash does not match the password: ok=%v err=%v", ok, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

// The exported function is the one the command calls: it must hash at the cost
// a sign-in through the UI gets, and the tests above pay for the cheap one.
func TestWritePasswordHashesAtTheDefaultCost(t *testing.T) {
	dir := t.TempDir()
	if _, err := WritePassword(dir, goodPassword, ""); err != nil {
		t.Fatalf("WritePassword: %v", err)
	}
	parsed, err := parseHash(strings.TrimSpace(storedContent(t, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if got := (cost{memory: parsed.memory, time: parsed.time, threads: parsed.threads}); got != defaultCost {
		t.Fatalf("cost = %+v, want %+v", got, defaultCost)
	}
}

func TestWritePasswordReplacesWhatIsThere(t *testing.T) {
	for name, seed := range map[string]func(t *testing.T, dir string){
		"an earlier password": func(t *testing.T, dir string) { writeHash(t, dir, otherPassword) },
		"a damaged file": func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, PasswordFileName), "not a hash\n", 0o644)
		},
		"an empty file": func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, PasswordFileName), "", 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			seed(t, dir)
			if _, err := writePassword(dir, goodPassword, "", cheap); err != nil {
				t.Fatalf("writePassword: %v", err)
			}
			phc := strings.TrimSpace(storedContent(t, dir))
			if ok, err := verifyPassword(phc, goodPassword); err != nil || !ok {
				t.Fatalf("the new password does not match: ok=%v err=%v", ok, err)
			}
			if ok, _ := verifyPassword(phc, otherPassword); ok {
				t.Fatal("the earlier password still matches")
			}
			info, err := os.Stat(filepath.Join(dir, PasswordFileName))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
			}
			if got := names(t, dir); len(got) != 1 {
				t.Fatalf("the directory holds %v; want the password file only", got)
			}
		})
	}
}

func TestWritePasswordRefusesAPasswordThatBreaksTheRules(t *testing.T) {
	cases := map[string]struct {
		password, token string
	}{
		"too short":              {"short", ""},
		"too long":               {strings.Repeat("a", MaxPasswordLength+1), ""},
		"not UTF-8":              {"valid-then-\xff\xfe-bytes", ""},
		"the MCP token":          {mcpToken, mcpToken},
		"the MCP token, blanked": {mcpToken, "  " + mcpToken + "\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeHash(t, dir, otherPassword)
			before := storedContent(t, dir)
			_, err := writePassword(dir, tc.password, tc.token, cheap)
			if !errors.Is(err, errBadPassword) {
				t.Fatalf("error = %v, want errBadPassword", err)
			}
			if strings.Contains(err.Error(), tc.password) {
				t.Fatalf("the error echoes the password: %v", err)
			}
			if storedContent(t, dir) != before {
				t.Fatal("the stored password changed")
			}
		})
	}
}

// A mistyped --data-dir must not make a directory with a password in it that
// the server never reads.
func TestWritePasswordNeedsADataDirectoryThatExists(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "typo")
	notDir := filepath.Join(base, "file")
	writeFile(t, notDir, "x", 0o600)

	for _, tc := range []struct{ name, dir, want string }{
		{"missing", missing, "the data directory " + missing + " does not exist"},
		{"a file", notDir, notDir + " is not a directory"},
		{"empty", " ", "no data directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := writePassword(tc.dir, goodPassword, "", cheap)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one that says %q", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the missing directory was created: %v", err)
	}
	if got := names(t, base); len(got) != 1 || got[0] != "file" {
		t.Fatalf("base holds %v; want only the file made for the test", got)
	}
}

func TestWritePasswordReportsTheAbsolutePath(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	path, err := writePassword("data", goodPassword, "", cheap)
	if err != nil {
		t.Fatalf("writePassword: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("path = %q, want an absolute path", path)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(base, "data", PasswordFileName))
	got, err := filepath.EvalSymlinks(path)
	if err != nil || got != want {
		t.Fatalf("path = %q (%v), want the file in %q", path, err, want)
	}
}

// The password is chosen before the first visit: the page asks for it, not for
// a new one, and nobody can claim the server in between.
func TestAPasswordWrittenBeforeTheFirstVisitClosesSetup(t *testing.T) {
	h := newHarness(t, "")
	if _, err := writePassword(h.dir, goodPassword, "", cheap); err != nil {
		t.Fatalf("writePassword: %v", err)
	}
	if h.guard.SetupOpen() {
		t.Fatal("setup is open")
	}
	if rep := h.do(http.MethodGet, statusPath, ""); rep.code != http.StatusOK || rep.text(t, "state") != "ready" {
		t.Fatalf("status = %d %s, want ready", rep.code, rep.body)
	}
	if rep := h.do(http.MethodPost, setupPath, pw(otherPassword)); rep.code != http.StatusConflict {
		t.Fatalf("setup = %d %s, want 409", rep.code, rep.body)
	}
	if rep := h.login(goodPassword); rep.code != http.StatusOK {
		t.Fatalf("login = %d %s, want 200", rep.code, rep.body)
	}
}

// A running server reads the file on every request, so the command takes
// effect at once and no earlier sign-in survives it.
func TestAPasswordWrittenFromOutsideEndsTheSessionsOfARunningServer(t *testing.T) {
	h := newHarness(t, "")
	token := h.mustSetup(goodPassword)
	if !h.works(token) {
		t.Fatal("the session does not work before the change")
	}
	if _, err := writePassword(h.dir, otherPassword, "", cheap); err != nil {
		t.Fatalf("writePassword: %v", err)
	}
	if h.works(token) {
		t.Fatal("the session survived the change of the password")
	}
	if rep := h.login(goodPassword); rep.code != http.StatusUnauthorized {
		t.Fatalf("login with the old password = %d, want 401", rep.code)
	}
	if rep := h.login(otherPassword); rep.code != http.StatusOK {
		t.Fatalf("login with the new password = %d %s, want 200", rep.code, rep.body)
	}
}

func TestRemovePasswordDeletesTheFileAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	writeHash(t, dir, goodPassword)
	writeFile(t, filepath.Join(dir, "instances.sqlite"), "data", 0o600)

	path, removed, err := RemovePassword(dir)
	if err != nil {
		t.Fatalf("RemovePassword: %v", err)
	}
	if !removed {
		t.Fatal("removed = false, want true")
	}
	if want := filepath.Join(dir, PasswordFileName); path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "instances.sqlite" {
		t.Fatalf("the directory holds %v; want instances.sqlite only", got)
	}
}

// Nothing to remove is not a failure, but it has to be said apart from a
// success: the path in the answer is how a mistyped --data-dir shows.
func TestRemovePasswordSaysWhenThereWasNothingToRemove(t *testing.T) {
	base := t.TempDir()
	empty := filepath.Join(base, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(base, "typo")

	for name, dir := range map[string]string{"an empty directory": empty, "a missing directory": missing} {
		t.Run(name, func(t *testing.T) {
			path, removed, err := RemovePassword(dir)
			if err != nil || removed {
				t.Fatalf("RemovePassword = removed %v, err %v; want neither", removed, err)
			}
			if want := filepath.Join(dir, PasswordFileName); path != want {
				t.Fatalf("path = %q, want %q", path, want)
			}
		})
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the missing directory was created: %v", err)
	}
}

func TestRemovePasswordNeedsAName(t *testing.T) {
	for _, dir := range []string{"", " \t"} {
		if path, removed, err := RemovePassword(dir); err == nil || removed || path != "" {
			t.Fatalf("RemovePassword(%q) = %q, %v, %v; want an error", dir, path, removed, err)
		}
	}
}

func TestRemovePasswordReportsTheAbsolutePath(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(base)
	path, _, err := RemovePassword("data")
	if err != nil {
		t.Fatalf("RemovePassword: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("path = %q, want an absolute path", path)
	}
}

func TestRemovingThePasswordReopensSetupAndEndsTheSessions(t *testing.T) {
	h := newHarness(t, "")
	token := h.mustSetup(goodPassword)

	if _, removed, err := RemovePassword(h.dir); err != nil || !removed {
		t.Fatalf("RemovePassword = removed %v, err %v", removed, err)
	}
	if h.works(token) {
		t.Fatal("the session survived the removal")
	}
	if rep := h.do(http.MethodGet, statusPath, ""); rep.text(t, "state") != "setup" {
		t.Fatalf("status = %s, want setup", rep.body)
	}
	if rep := h.do(http.MethodPost, setupPath, pw(otherPassword)); rep.code != http.StatusCreated {
		t.Fatalf("setup = %d %s, want 201", rep.code, rep.body)
	}
}

// ADMIN_TOKEN keeps the server shut to first visitors whether or not a password
// is stored, so removing the password is never an invitation.
func TestRemovingThePasswordKeepsSetupClosedWithAnAdminToken(t *testing.T) {
	h := newHarness(t, adminToken)
	if _, err := writePassword(h.dir, goodPassword, "", cheap); err != nil {
		t.Fatalf("writePassword: %v", err)
	}
	if _, removed, err := RemovePassword(h.dir); err != nil || !removed {
		t.Fatalf("RemovePassword = removed %v, err %v", removed, err)
	}
	if h.guard.SetupOpen() {
		t.Fatal("setup is open")
	}
	if rep := h.do(http.MethodPost, setupPath, pw(otherPassword)); rep.code != http.StatusConflict {
		t.Fatalf("setup = %d %s, want 409", rep.code, rep.body)
	}
	if !h.works(adminToken) {
		t.Fatal("ADMIN_TOKEN stopped working")
	}
}
