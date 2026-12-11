package adminauth

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestFile(t *testing.T) (*passwordFile, string) {
	t.Helper()
	dir := t.TempDir()
	return &passwordFile{path: filepath.Join(dir, PasswordFileName)}, dir
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func TestReadReportsAMissingFileAsAbsent(t *testing.T) {
	f, _ := newTestFile(t)
	snap := f.read()
	if snap.state != fileAbsent || snap.err != nil || snap.data != nil {
		t.Fatalf("read of a missing file = %+v; want absent", snap)
	}
}

func TestReadReturnsTheBytesOfTheFile(t *testing.T) {
	f, _ := newTestFile(t)
	writeFile(t, f.path, "line\n", 0o600)
	snap := f.read()
	if snap.state != fileFound || string(snap.data) != "line\n" {
		t.Fatalf("read = %+v; want the file", snap)
	}
}

// An empty file is a file: it must not read as "no password yet", which would
// open the first-visit setup to whoever comes first.
func TestReadDistinguishesAnEmptyFileFromNoFile(t *testing.T) {
	f, _ := newTestFile(t)
	writeFile(t, f.path, "", 0o600)
	snap := f.read()
	if snap.state != fileFound || len(snap.data) != 0 {
		t.Fatalf("read of an empty file = %+v; want found, empty", snap)
	}
	if _, err := snap.hash(); !errors.Is(err, errBadHash) {
		t.Fatalf("hash of an empty file = %v; want errBadHash", err)
	}
}

func TestReadRefusesWhatIsNotAPasswordFile(t *testing.T) {
	t.Run("directory", func(t *testing.T) {
		f, _ := newTestFile(t)
		if err := os.Mkdir(f.path, 0o700); err != nil {
			t.Fatal(err)
		}
		if snap := f.read(); snap.state != fileUnusable || snap.err == nil {
			t.Fatalf("read of a directory = %+v; want unusable", snap)
		}
	})
	t.Run("too large", func(t *testing.T) {
		f, _ := newTestFile(t)
		writeFile(t, f.path, strings.Repeat("x", maxFileBytes+1), 0o600)
		if snap := f.read(); snap.state != fileUnusable || snap.err == nil {
			t.Fatalf("read of a %d-byte file = %+v; want unusable", maxFileBytes+1, snap)
		}
	})
	t.Run("dangling symlink", func(t *testing.T) {
		f, dir := newTestFile(t)
		if err := os.Symlink(filepath.Join(dir, "nowhere"), f.path); err != nil {
			t.Skipf("symlinks are not available: %v", err)
		}
		// Reading it as "absent" would let setup begin, and setup could not
		// create the file anyway.
		if snap := f.read(); snap.state != fileUnusable {
			t.Fatalf("read of a dangling symlink = %+v; want unusable", snap)
		}
	})
	t.Run("symlink to a file", func(t *testing.T) {
		f, dir := newTestFile(t)
		target := filepath.Join(dir, "elsewhere")
		writeFile(t, target, "content\n", 0o600)
		if err := os.Symlink(target, f.path); err != nil {
			t.Skipf("symlinks are not available: %v", err)
		}
		if snap := f.read(); snap.state != fileFound || string(snap.data) != "content\n" {
			t.Fatalf("read through a symlink = %+v; want the file", snap)
		}
	})
}

func TestCreateWritesAPrivateFile(t *testing.T) {
	f, _ := newTestFile(t)
	if err := f.create([]byte("hash\n")); err != nil {
		t.Fatalf("create: %v", err)
	}
	info, err := os.Stat(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	if snap := f.read(); string(snap.data) != "hash\n" {
		t.Fatalf("content = %q", snap.data)
	}
}

func TestCreateNeverReplacesAFile(t *testing.T) {
	f, _ := newTestFile(t)
	writeFile(t, f.path, "first\n", 0o600)
	if err := f.create([]byte("second\n")); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("create over a file = %v; want fs.ErrExist", err)
	}
	if snap := f.read(); string(snap.data) != "first\n" {
		t.Fatalf("the existing file was changed to %q", snap.data)
	}
}

// Two first visitors at once: one wins, the other is told the password is
// already set, and the file holds exactly the winner's hash.
func TestCreateHasOneWinnerAmongManyCallers(t *testing.T) {
	f, _ := newTestFile(t)
	const callers = 32
	var wins atomic.Int32
	var wg sync.WaitGroup
	winners := make(chan string, callers)
	for i := range callers {
		wg.Go(func() {
			content := "hash-" + string(rune('a'+i%26)) + string(rune('A'+i/26)) + "\n"
			switch err := f.create([]byte(content)); {
			case err == nil:
				wins.Add(1)
				winners <- content
			case !errors.Is(err, fs.ErrExist):
				t.Errorf("create: %v", err)
			}
		})
	}
	wg.Wait()
	close(winners)
	if wins.Load() != 1 {
		t.Fatalf("%d callers created the file, want 1", wins.Load())
	}
	if got, want := string(f.read().data), <-winners; got != want {
		t.Fatalf("the file holds %q, the winner wrote %q", got, want)
	}
}

func TestCreateLeavesNoFileWhenItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	f, dir := newTestFile(t)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := f.create([]byte("hash\n")); err == nil || errors.Is(err, fs.ErrExist) {
		t.Fatalf("create in a read-only directory = %v; want a write error", err)
	}
	_ = os.Chmod(dir, 0o700)
	if f.read().state != fileAbsent {
		t.Fatal("a failed create left a file behind")
	}
}

func TestReplaceSwapsTheContentOfAKnownFile(t *testing.T) {
	f, dir := newTestFile(t)
	writeFile(t, f.path, "old\n", 0o600)
	if err := f.replace([]byte("old\n"), []byte("new\n")); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got := string(f.read().data); got != "new\n" {
		t.Fatalf("content = %q, want the new one", got)
	}
	info, err := os.Stat(f.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode after replace = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the directory holds %v after replace (%v); want only the password file", entries, err)
	}
}

// The password was verified against the old bytes. If another request or the
// command line changed the file since, the new password must not overwrite
// that change.
func TestReplaceRefusesAFileThatChanged(t *testing.T) {
	f, _ := newTestFile(t)
	writeFile(t, f.path, "someone else's\n", 0o600)
	if err := f.replace([]byte("old\n"), []byte("new\n")); !errors.Is(err, errChanged) {
		t.Fatalf("replace of a changed file = %v; want errChanged", err)
	}
	if got := string(f.read().data); got != "someone else's\n" {
		t.Fatalf("content = %q; the changed file was overwritten", got)
	}

	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if err := f.replace([]byte("old\n"), []byte("new\n")); !errors.Is(err, errChanged) {
		t.Fatalf("replace of a removed file = %v; want errChanged", err)
	}
	if f.read().state != fileAbsent {
		t.Fatal("replace created a file that had been removed")
	}
}

// Many password changes that all verified against the same bytes: one wins,
// the others find the file changed.
func TestReplaceHasOneWinnerAmongManyCallers(t *testing.T) {
	f, _ := newTestFile(t)
	writeFile(t, f.path, "old\n", 0o600)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			switch err := f.replace([]byte("old\n"), []byte("new-"+string(rune('a'+i))+"\n")); {
			case err == nil:
				wins.Add(1)
			case !errors.Is(err, errChanged):
				t.Errorf("replace: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d replacements succeeded, want 1", wins.Load())
	}
}

func TestSnapshotHashIsTheOneLineOfTheFile(t *testing.T) {
	phc, err := hashPassword("some password", cheap)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"newline":          phc + "\n",
		"no newline":       phc,
		"crlf":             phc + "\r\n",
		"surrounding":      "  " + phc + " \n\n",
		"leading newlines": "\n\n" + phc + "\n",
	} {
		snap := snapshot{state: fileFound, data: []byte(content)}
		got, err := snap.hash()
		if err != nil || got != phc {
			t.Errorf("%s: hash = %q, %v; want the PHC string", name, got, err)
		}
	}
	for name, content := range map[string]string{
		"empty":      "",
		"whitespace": " \n\t\n",
		"two lines":  phc + "\n" + phc + "\n",
		"a comment":  "# the password\n" + phc + "\n",
	} {
		snap := snapshot{state: fileFound, data: []byte(content)}
		if got, err := snap.hash(); !errors.Is(err, errBadHash) {
			t.Errorf("%s: hash = %q, %v; want errBadHash", name, got, err)
		}
	}
	for name, snap := range map[string]snapshot{
		"absent":   {state: fileAbsent},
		"unusable": {state: fileUnusable, err: errors.New("broken")},
	} {
		if _, err := snap.hash(); err == nil {
			t.Errorf("%s: hash succeeded", name)
		}
	}
}

func TestEpochFollowsTheBytesOfTheFile(t *testing.T) {
	absent, ok := snapshot{state: fileAbsent}.epoch()
	if !ok {
		t.Fatal("an absent file has no epoch")
	}
	empty, ok := snapshot{state: fileFound}.epoch()
	if !ok || empty == absent {
		t.Fatalf("an empty file has epoch %x, as the absent file's %x (ok = %v)", empty, absent, ok)
	}
	a, _ := snapshot{state: fileFound, data: []byte("a\n")}.epoch()
	b, _ := snapshot{state: fileFound, data: []byte("b\n")}.epoch()
	again, _ := snapshot{state: fileFound, data: []byte("a\n")}.epoch()
	if a == b || a != again {
		t.Fatal("the epoch does not follow the bytes of the file")
	}
	if _, ok := (snapshot{state: fileUnusable, err: errors.New("broken")}).epoch(); ok {
		t.Fatal("an unusable file has an epoch: sessions would stay valid across a damaged file")
	}
}
