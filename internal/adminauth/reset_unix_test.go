//go:build unix

package adminauth

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The server treats anything at the path as a password that is set but cannot be
// used, and stays closed. Removing the password has to clear all of it, or the
// way out of that state would not work.
func TestRemovePasswordClearsWhatBlocksThePath(t *testing.T) {
	cases := map[string]func(t *testing.T, dir, path string){
		"a dangling symbolic link": func(t *testing.T, dir, path string) {
			if err := os.Symlink(filepath.Join(dir, "nowhere"), path); err != nil {
				t.Fatal(err)
			}
		},
		"a symbolic link to a file": func(t *testing.T, dir, path string) {
			writeFile(t, filepath.Join(dir, "target"), "keep me", 0o600)
			if err := os.Symlink(filepath.Join(dir, "target"), path); err != nil {
				t.Fatal(err)
			}
		},
		"an empty directory": func(t *testing.T, dir, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"a FIFO": func(t *testing.T, dir, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, seed := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, PasswordFileName)
			seed(t, dir, path)

			if _, removed, err := RemovePassword(dir); err != nil || !removed {
				t.Fatalf("RemovePassword = removed %v, err %v", removed, err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the path is still there: %v", err)
			}
			if snap := readSnapshot(path); snap.state != fileAbsent {
				t.Fatalf("the server would still find %v at the path", snap.state)
			}
			// What a link pointed at is not the password file.
			if target := filepath.Join(dir, "target"); name == "a symbolic link to a file" {
				if data, err := os.ReadFile(target); err != nil || string(data) != "keep me" {
					t.Fatalf("the target of the link was touched: %q, %v", data, err)
				}
			}
		})
	}
}

// Something in the way that holds files is not ours to delete.
func TestRemovePasswordLeavesADirectoryWithFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, PasswordFileName)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(path, "precious"), "x", 0o600)

	_, removed, err := RemovePassword(dir)
	if err == nil || removed {
		t.Fatalf("RemovePassword = removed %v, err %v; want an error", removed, err)
	}
	if _, statErr := os.Stat(filepath.Join(path, "precious")); statErr != nil {
		t.Fatalf("the files in the directory were touched: %v", statErr)
	}
}

func TestRemovePasswordReportsADirectoryItCannotChange(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	writeHash(t, dir, goodPassword)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	_, removed, err := RemovePassword(dir)
	if err == nil || removed {
		t.Fatalf("RemovePassword = removed %v, err %v; want an error", removed, err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, PasswordFileName)); statErr != nil {
		t.Fatalf("the file is gone: %v", statErr)
	}
}

func TestWritePasswordKeepsTheStoredPasswordWhenItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	writeHash(t, dir, otherPassword)
	before := storedContent(t, dir)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if _, err := writePassword(dir, goodPassword, "", cheap); err == nil {
		t.Fatal("writePassword succeeded in a directory that cannot be written")
	}
	if storedContent(t, dir) != before {
		t.Fatal("the stored password changed")
	}
	if got := names(t, dir); len(got) != 1 {
		t.Fatalf("the directory holds %v; want the password file only", got)
	}
}
