package adminauth

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RemovePassword deletes the password file in dataDir, so that the next visit to
// the management UI chooses a new password. With ADMIN_TOKEN configured nobody
// is invited: setup stays closed and that token signs in.
//
// It returns the absolute path it looked at and whether anything was there to
// delete, so that a mistyped directory does not pass for a success.
//
// Whatever is at the path goes: the server treats a damaged file, a link or a
// directory there as a password that is set but cannot be used, and refuses
// every sign-in until it is gone. A directory goes only when it is empty. The
// data directory itself is not created.
//
// A running server reads the file on every request, so the change reaches it
// at once and no session outlives it.
func RemovePassword(dataDir string) (path string, removed bool, err error) {
	path, err = passwordFilePath(dataDir)
	if err != nil {
		return "", false, err
	}
	switch err := os.Remove(path); {
	case err == nil:
		return path, true, nil
	case errors.Is(err, fs.ErrNotExist):
		return path, false, nil
	default:
		return path, false, removeError(path, err)
	}
}

// WritePassword stores the hash of password in dataDir as the admin password,
// replacing the one there, and returns the absolute path of the file. It is what
// a visit to the setup page does, without the page: no first visitor gets to
// choose the password in between, and a running server ends every session at
// its next request.
//
// Whatever else is at the path is replaced as RemovePassword would remove it: a
// damaged file, a link or an empty directory. A directory with files in it is
// not, and the error says so.
//
// The password follows the rules of CheckPassword; mcpToken is AUTH_TOKEN, or
// blank. The data directory must exist: a mistyped one would otherwise be given
// a password that the server never reads.
func WritePassword(dataDir, password, mcpToken string) (path string, err error) {
	return writePassword(dataDir, password, mcpToken, defaultCost)
}

func writePassword(dataDir, password, mcpToken string, c cost) (string, error) {
	if err := CheckPassword(password, mcpToken); err != nil {
		return "", err
	}
	path, err := passwordFilePath(dataDir)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("admin password: the data directory %s does not exist", dir)
	case err != nil:
		return "", fmt.Errorf("admin password: data directory %s: %w", dir, err)
	case !info.IsDir():
		return "", fmt.Errorf("admin password: %s is not a directory", dir)
	}
	phc, err := hashPassword(password, c)
	if err != nil {
		return "", err
	}
	if err := writeAtomic(path, []byte(phc+"\n")); err != nil {
		return "", err
	}
	return path, nil
}

// passwordFilePath is the absolute path of the password file in dataDir.
func passwordFilePath(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("admin password: no data directory")
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return "", fmt.Errorf("admin password: resolve the data directory %q: %w", dataDir, err)
	}
	return filepath.Join(dir, PasswordFileName), nil
}
