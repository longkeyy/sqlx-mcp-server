package main

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

// resetPassword runs "sql-mcp admin reset-password" with args and the given
// standard input.
func resetPassword(t *testing.T, stdin string, env map[string]string, args ...string) runResult {
	t.Helper()
	return runOnce(t, append([]string{"admin", "reset-password"}, args...), env, strings.NewReader(stdin))
}

// storedPasswordMatches checks the password file the way any argon2id verifier
// would, without the code of the program, so that the format is checked as well.
func storedPasswordMatches(t *testing.T, dataDir, password string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dataDir, passwordFile))
	if err != nil {
		t.Fatalf("read the password file: %v", err)
	}
	line, ok := strings.CutSuffix(string(data), "\n")
	parts := strings.Split(line, "$")
	if !ok || len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		t.Fatalf("the password file is not one argon2id line: %q", data)
	}
	var memory, passes uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &threads); err != nil {
		t.Fatalf("parameters %q: %v", parts[3], err)
	}
	salt, errSalt := base64.RawStdEncoding.DecodeString(parts[4])
	want, errKey := base64.RawStdEncoding.DecodeString(parts[5])
	if errSalt != nil || errKey != nil {
		t.Fatalf("salt or key is not base64: %v, %v", errSalt, errKey)
	}
	got := argon2.IDKey([]byte(password), salt, passes, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func fileMissing(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// A server that is running reads the password file on every request, so the
// command reaches it without a restart: the password is forgotten, everyone is
// signed out, and the next visitor is asked for a new one.
func TestAdminResetPasswordForgetsThePasswordOfARunningServer(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	server, _, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}, nil)
	session := adminSignIn(t, server, "/api/admin/setup", randomToken(t), http.StatusCreated)
	if code := adminStatus(t, server, session); code != http.StatusOK {
		t.Fatalf("the session before the reset status=%d, want 200", code)
	}

	res := resetPassword(t, "", nil, "--data-dir", dataDir)
	if res.code != exitOK || res.stderr != "" {
		t.Fatalf("exit code=%d stderr=%q, want %d and nothing on stderr", res.code, res.stderr, exitOK)
	}
	if !strings.Contains(res.stdout, "Removed "+path) {
		t.Fatalf("stdout must name the file it removed: %q", res.stdout)
	}
	if !strings.Contains(res.stdout, "--password-stdin") {
		t.Fatalf("stdout must say how to choose the password before anyone else does: %q", res.stdout)
	}
	if !fileMissing(t, path) {
		t.Fatal("the password file is still there")
	}

	if code := adminStatus(t, server, session); code != http.StatusUnauthorized {
		t.Fatalf("the session after the reset status=%d, want 401", code)
	}
	if state, set := adminState(t, server); state != "setup" || set {
		t.Fatalf("status = %q, password %v; want setup and no password", state, set)
	}
	adminSignIn(t, server, "/api/admin/setup", randomToken(t), http.StatusCreated)
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// --password-stdin chooses the password from the command line, so that the page
// is never open to a first visitor in between.
func TestAdminResetPasswordFromStandardInputReplacesThePassword(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	server, _, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}, nil)
	oldPassword, newPassword := randomToken(t), "a new password, with spaces"
	session := adminSignIn(t, server, "/api/admin/setup", oldPassword, http.StatusCreated)

	res := resetPassword(t, newPassword+"\n", nil, "--password-stdin", "--data-dir", dataDir)
	if res.code != exitOK || res.stderr != "" {
		t.Fatalf("exit code=%d stderr=%q, want %d and nothing on stderr", res.code, res.stderr, exitOK)
	}
	if !strings.Contains(res.stdout, "Set the admin password in "+path) || strings.Contains(res.stdout, newPassword) {
		t.Fatalf("stdout must name the file and not echo the password: %q", res.stdout)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("password file: err=%v, want a file with mode 0600", err)
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("a temporary file was left behind: %s", entry.Name())
		}
	}

	if code := adminStatus(t, server, session); code != http.StatusUnauthorized {
		t.Fatalf("the session from before the reset status=%d, want 401", code)
	}
	if state, set := adminState(t, server); state != "ready" || !set {
		t.Fatalf("status = %q, password %v; want ready and a password: nobody was invited to choose one", state, set)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusConflict {
		t.Fatalf("setup after the reset status=%d, want 409", resp.Code)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/login", `{"password":"`+oldPassword+`"}`, ""); resp.Code != http.StatusUnauthorized {
		t.Fatalf("login with the old password status=%d, want 401", resp.Code)
	}
	again := adminSignIn(t, server, "/api/admin/login", newPassword, http.StatusOK)
	if code := adminStatus(t, server, again); code != http.StatusOK {
		t.Fatalf("the session from the new password status=%d, want 200", code)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// The password can be chosen before the first start, in a directory that
// exists, and the first start then asks for it instead of offering to set it.
func TestAdminResetPasswordCanChooseThePasswordBeforeTheFirstStart(t *testing.T) {
	dataDir := t.TempDir()
	password := randomToken(t)
	if res := resetPassword(t, password+"\n", nil, "--password-stdin", "--data-dir", dataDir); res.code != exitOK {
		t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
	}

	server, stderr, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}, nil)
	if log := stderr.String(); !strings.Contains(log, "Admin password: set ("+filepath.Join(dataDir, passwordFile)+")") || strings.Contains(log, "Warning") {
		t.Fatalf("the startup log must say that a password is set, and warn about nothing: %q", log)
	}
	if state, set := adminState(t, server); state != "ready" || !set {
		t.Fatalf("status = %q, password %v; want ready and a password", state, set)
	}
	adminSignIn(t, server, "/api/admin/login", password, http.StatusOK)
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}

// What is typed is what is hashed, but for the line break that ends the line.
func TestAdminResetPasswordTakesTheFirstLineAsTyped(t *testing.T) {
	for _, tc := range []struct{ name, stdin, want string }{
		{"LF", "secret one two\n", "secret one two"},
		{"CRLF", "secret one two\r\n", "secret one two"},
		{"no line break", "secret one two", "secret one two"},
		{"more lines", "secret one two\nsecond line\n", "secret one two"},
		{"blanks are part of it", "  secret one two  \n", "  secret one two  "},
		{"not ASCII", "päss wörd — 密码密码密码\n", "päss wörd — 密码密码密码"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			res := resetPassword(t, tc.stdin, nil, "--password-stdin", "--data-dir", dataDir)
			if res.code != exitOK {
				t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
			}
			if !storedPasswordMatches(t, dataDir, tc.want) {
				t.Fatalf("the stored hash is not that of %q", tc.want)
			}
		})
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("the pipe broke") }

// Nothing is written when there is no password to write, and the one that is
// stored stays. The messages say what to change and never echo what was typed.
func TestAdminResetPasswordRefusesWhatItCannotUse(t *testing.T) {
	long := strings.Repeat("x", 5000)
	for _, tc := range []struct {
		name  string
		stdin string
		want  string
	}{
		{"nothing on standard input", "", "no password was given"},
		{"an empty line", "\n", "no password was given"},
		{"too short", "short\n", "use 10 to 256 characters"},
		{"too long", strings.Repeat("x", 257) + "\n", "use 10 to 256 characters"},
		{"a line far too long", long + "\n", "too long"},
		{"not UTF-8", "valid-then-\xff\xfe-bytes\n", "valid UTF-8"},
		{"the MCP token", "the-mcp-token-of-this-test\n", "AUTH_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			path := filepath.Join(dataDir, passwordFile)
			if res := resetPassword(t, "the password so far\n", nil, "--password-stdin", "--data-dir", dataDir); res.code != exitOK {
				t.Fatalf("setting the first password: exit code=%d stderr=%q", res.code, res.stderr)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			env := map[string]string{"AUTH_TOKEN": "the-mcp-token-of-this-test"}
			res := resetPassword(t, tc.stdin, env, "--password-stdin", "--data-dir", dataDir)
			if res.code != exitUsage || res.stdout != "" {
				t.Fatalf("exit code=%d stdout=%q, want %d and nothing on stdout", res.code, res.stdout, exitUsage)
			}
			if !strings.Contains(res.stderr, tc.want) {
				t.Fatalf("stderr must say %q: %q", tc.want, res.stderr)
			}
			if typed := strings.TrimSpace(tc.stdin); len(typed) > 4 && strings.Contains(res.stderr, typed) {
				t.Fatalf("stderr echoes what was typed: %q", res.stderr)
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
				t.Fatalf("the stored password changed: %v", err)
			}
		})
	}

	t.Run("standard input cannot be read", func(t *testing.T) {
		dataDir := t.TempDir()
		var res runResult
		res = runOnce(t, []string{"admin", "reset-password", "--password-stdin", "--data-dir", dataDir}, nil, brokenReader{})
		if res.code != exitUsage || !strings.Contains(res.stderr, "the pipe broke") {
			t.Fatalf("exit code=%d stderr=%q, want %d and the reason", res.code, res.stderr, exitUsage)
		}
		if !fileMissing(t, filepath.Join(dataDir, passwordFile)) {
			t.Fatal("a password file was written")
		}
	})
	t.Run("no standard input at all", func(t *testing.T) {
		dataDir := t.TempDir()
		res := runOnce(t, []string{"admin", "reset-password", "--password-stdin", "--data-dir", dataDir}, nil, nil)
		if res.code != exitUsage || !strings.Contains(res.stderr, "no password was given") {
			t.Fatalf("exit code=%d stderr=%q, want %d", res.code, res.stderr, exitUsage)
		}
	})
}

// A mistyped --data-dir must not look like a success, and must not make a
// directory with a password in it that no server reads.
func TestAdminResetPasswordNamesTheFileItLookedAt(t *testing.T) {
	base := t.TempDir()
	empty := filepath.Join(base, "empty")
	missing := filepath.Join(base, "typo")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{empty, missing} {
		res := resetPassword(t, "", nil, "--data-dir", dir)
		if res.code != exitOK || res.stderr != "" {
			t.Fatalf("%s: exit code=%d stderr=%q, want %d and nothing on stderr", dir, res.code, res.stderr, exitOK)
		}
		want := "There is no admin password file at " + filepath.Join(dir, passwordFile) + "; nothing was removed"
		if !strings.Contains(res.stdout, want) || strings.Contains(res.stdout, "Removed") {
			t.Fatalf("%s: stdout must say that nothing was removed: %q", dir, res.stdout)
		}
		if !strings.Contains(res.stdout, "--data-dir") {
			t.Fatalf("%s: stdout must point to the directory setting: %q", dir, res.stdout)
		}
	}

	res := resetPassword(t, "a long enough password\n", nil, "--password-stdin", "--data-dir", missing)
	if res.code != exitRuntime || !strings.Contains(res.stderr, "the data directory "+missing+" does not exist") || res.stdout != "" {
		t.Fatalf("exit code=%d stdout=%q stderr=%q, want %d and the missing directory named", res.code, res.stdout, res.stderr, exitRuntime)
	}
	if !fileMissing(t, missing) {
		t.Fatal("the data directory was created")
	}
}

// The directory is chosen the way serve chooses it: --data-dir, then DATA_DIR,
// then ./data.
func TestAdminResetPasswordFindsTheDataDirectoryLikeServe(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()

	res := resetPassword(t, "a long enough password\n", nil, "--password-stdin")
	if res.code != exitOK {
		t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
	}
	if !storedPasswordMatches(t, "data", "a long enough password") {
		t.Fatal("the password is not in ./data")
	}
	absolute, err := filepath.Abs(filepath.Join("data", passwordFile))
	if err != nil || !strings.Contains(res.stdout, absolute) {
		t.Fatalf("stdout must give the absolute path %q: %q", absolute, res.stdout)
	}

	// DATA_DIR wins over ./data.
	if res := resetPassword(t, "another long password\n", map[string]string{"DATA_DIR": other}, "--password-stdin"); res.code != exitOK {
		t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
	}
	if !storedPasswordMatches(t, other, "another long password") || !storedPasswordMatches(t, "data", "a long enough password") {
		t.Fatal("DATA_DIR must decide where the password goes, and leave ./data alone")
	}

	// The flag wins over DATA_DIR.
	if res := resetPassword(t, "", map[string]string{"DATA_DIR": other}, "--data-dir", "data"); res.code != exitOK {
		t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
	}
	if !fileMissing(t, filepath.Join("data", passwordFile)) || fileMissing(t, filepath.Join(other, passwordFile)) {
		t.Fatal("--data-dir must win over DATA_DIR")
	}
}

// The command is how an operator gets out of a password that is forgotten or a
// file that is damaged. A server that does not start because of its settings
// must not keep them from it, and the command starts nothing.
func TestAdminResetPasswordNeedsNoWorkingServerSetup(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	if err := os.WriteFile(path, []byte("this is not a hash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"ADMIN_TOKEN":       "short",
		"ALLOWED_HOSTS":     "not a host!",
		"DEFAULT_DB":        "missing",
		"DB_BROKEN_URL":     "::not a url::",
		"LISTEN":            "nonsense",
		"AUTH_TOKEN":        "",
		"DB_MAX_OPEN_CONNS": "many",
	}

	res := resetPassword(t, "a long enough password\n", env, "--password-stdin", "--data-dir", dataDir)
	if res.code != exitOK || res.stderr != "" {
		t.Fatalf("exit code=%d stderr=%q, want %d and nothing on stderr", res.code, res.stderr, exitOK)
	}
	if !storedPasswordMatches(t, dataDir, "a long enough password") {
		t.Fatal("the damaged file was not replaced")
	}
	if entries, _ := os.ReadDir(dataDir); len(entries) != 1 {
		t.Fatalf("the data directory holds %d entries, want the password file only: the command must not create the stores", len(entries))
	}

	res = resetPassword(t, "", env, "--data-dir", dataDir)
	if res.code != exitOK || res.stderr != "" || !fileMissing(t, path) {
		t.Fatalf("exit code=%d stderr=%q, want the file removed and nothing on stderr", res.code, res.stderr)
	}
}

func TestAdminCommandErrorsAreUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"admin"},
		{"admin", "bogus"},
		{"admin", "reset-password", "extra"},
		{"serve", "--password-stdin"},
	} {
		res := runOnce(t, args, nil, strings.NewReader(""))
		if res.code != exitUsage || res.stdout != "" || !strings.Contains(res.stderr, "Configuration error") {
			t.Fatalf("%v: exit code=%d stdout=%q stderr=%q, want %d", args, res.code, res.stdout, res.stderr, exitUsage)
		}
	}
	res := runOnce(t, []string{"admin", "--help"}, nil, nil)
	if res.code != exitOK || !strings.Contains(res.stdout, "sql-mcp admin reset-password") {
		t.Fatalf("admin --help: exit code=%d stdout=%q", res.code, res.stdout)
	}
}

// The longest password the rules allow, in the characters that take most bytes,
// with the longest line break, must fit in what is read.
func TestAdminResetPasswordAcceptsTheLongestPassword(t *testing.T) {
	password := strings.Repeat("𝔸", 256)
	if len(password) != 1024 {
		t.Fatalf("the test password has %d bytes, want 1024", len(password))
	}
	dataDir := t.TempDir()
	res := resetPassword(t, password+"\r\n", nil, "--password-stdin", "--data-dir", dataDir)
	if res.code != exitOK {
		t.Fatalf("exit code=%d stderr=%q", res.code, res.stderr)
	}
	if !storedPasswordMatches(t, dataDir, password) {
		t.Fatal("the stored hash is not that of the password")
	}
}

// Whatever is at the path goes, but a directory with files in it is not the
// command's to delete, with a password on standard input or without one.
func TestAdminResetPasswordReportsWhatItCannotRemove(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "precious"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, run := range map[string]func() runResult{
		"without a password": func() runResult { return resetPassword(t, "", nil, "--data-dir", dataDir) },
		"with a password on standard input": func() runResult {
			return resetPassword(t, randomToken(t)+"\n", nil, "--password-stdin", "--data-dir", dataDir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := run()
			if res.code != exitRuntime || res.stdout != "" || !strings.HasPrefix(res.stderr, "Error: ") || strings.Count(res.stderr, path) != 1 {
				t.Fatalf("exit code=%d stdout=%q stderr=%q, want %d, the path once and nothing on stdout", res.code, res.stdout, res.stderr, exitRuntime)
			}
			if _, err := os.Stat(filepath.Join(path, "precious")); err != nil {
				t.Fatalf("the files in the directory were touched: %v", err)
			}
			if got, err := os.ReadDir(dataDir); err != nil || len(got) != 1 {
				t.Fatalf("the data directory holds %v, %v; want the directory in the way only", got, err)
			}
		})
	}
}

// A directory in the way leaves a server with a password it cannot use. The
// command with a password on standard input is a way out, as the one without is,
// and it leaves no moment in which a first visitor could choose the password.
func TestAdminResetPasswordFromStandardInputClearsADirectoryInTheWay(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, passwordFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	server, _, stop := startServe(t, []string{"serve", "--listen", "127.0.0.1:0", "--data-dir", dataDir}, nil)
	password := randomToken(t)
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/login", `{"password":"`+password+`"}`, ""); resp.Code != http.StatusInternalServerError {
		t.Fatalf("login with a directory at the path status=%d, want 500", resp.Code)
	}

	res := resetPassword(t, password+"\n", nil, "--password-stdin", "--data-dir", dataDir)
	if res.code != exitOK || res.stderr != "" || !strings.Contains(res.stdout, "Set the admin password in "+path) {
		t.Fatalf("exit code=%d stdout=%q stderr=%q, want %d and the path", res.code, res.stdout, res.stderr, exitOK)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("password file: %v, err=%v; want a regular file with mode 0600", info, err)
	}
	if !storedPasswordMatches(t, dataDir, password) {
		t.Fatal("the stored password is not the one given")
	}
	if state, set := adminState(t, server); state != "ready" || !set {
		t.Fatalf("status = %q, password %v; want ready and a password: nobody was invited to choose one", state, set)
	}
	if resp := apiCall(t, server, http.MethodPost, "/api/admin/setup", `{"password":"`+randomToken(t)+`"}`, ""); resp.Code != http.StatusConflict {
		t.Fatalf("setup after the reset status=%d, want 409", resp.Code)
	}
	adminSignIn(t, server, "/api/admin/login", password, http.StatusOK)
	if code := stop(); code != exitOK {
		t.Fatalf("exit code=%d, want %d", code, exitOK)
	}
}
