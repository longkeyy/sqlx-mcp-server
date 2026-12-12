package adminauth

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// PasswordFileName is the file in the data directory that holds the hash
	// of the admin password: one PHC line, mode 0600.
	PasswordFileName = "admin-password.hash"

	passwordFilePerm = 0o600

	// maxFileBytes bounds what is read. A hash with the largest parameters
	// is under 300 bytes.
	maxFileBytes = 4096
)

// errChanged is returned by replace when the file is no longer what the
// caller verified a password against.
var errChanged = errors.New("the admin password changed in the meantime")

type fileState int

const (
	// fileAbsent: there is no file. The first visit may set the password.
	fileAbsent fileState = iota
	// fileFound: a regular file was read, whatever it holds, even nothing.
	fileFound
	// fileUnusable: something is at the path that cannot be read as the
	// password file. It is never treated as absent: that would open the
	// first-visit setup to whoever arrives first.
	fileUnusable
)

// snapshot is one reading of the password file. Everything that follows from
// a request, the check of the password and the epoch of the session it
// starts, comes from the same snapshot, so that a change between two reads
// cannot pair a password with the wrong file.
type snapshot struct {
	state fileState
	data  []byte // the bytes, for fileFound
	err   error  // why, for fileUnusable
}

// epoch identifies the content of the password file. A session is valid only
// while the file still has the epoch it was issued under, so changing or
// removing the file ends every session, from any process.
type epoch [sha256.Size]byte

// hash returns the PHC string in the file. The file is one line; whitespace
// around it is ignored. Anything else is an unusable hash.
func (s snapshot) hash() (string, error) {
	switch s.state {
	case fileFound:
		line := strings.TrimSpace(string(s.data))
		if line == "" || strings.ContainsAny(line, "\r\n") {
			return "", fmt.Errorf("%w: the file must hold one line", errBadHash)
		}
		return line, nil
	case fileUnusable:
		return "", s.err
	default:
		return "", errors.New("admin password: no password is set")
	}
}

// epoch returns the epoch of the snapshot. An absent file and an empty file
// differ, and an unusable one has none: no session survives a damaged file.
func (s snapshot) epoch() (epoch, bool) {
	switch s.state {
	case fileAbsent:
		return epoch{}, true
	case fileFound:
		return sha256.Sum256(s.data), true
	default:
		return epoch{}, false
	}
}

// passwordFile is the file of the hash. The lock keeps a reader from seeing a
// file that is half written and makes replace a compare-and-swap; it is never
// held while a password is hashed.
type passwordFile struct {
	path string
	mu   sync.RWMutex
}

// read returns the current state of the file. It never blocks on what is at
// the path, and never creates or changes anything.
func (f *passwordFile) read() snapshot {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return readSnapshot(f.path)
}

func readSnapshot(path string) snapshot {
	unusable := func(err error) snapshot {
		return snapshot{state: fileUnusable, err: fmt.Errorf("admin password: %s: %w", path, err)}
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return snapshot{state: fileAbsent}
	}
	// Stat follows a symbolic link; one that points nowhere fails here and
	// is unusable, not absent.
	info, err := os.Stat(path)
	if err != nil {
		return unusable(err)
	}
	// The type is checked before the file is opened: opening a FIFO blocks
	// until a writer appears.
	if !info.Mode().IsRegular() {
		return unusable(errors.New("not a regular file"))
	}
	if info.Size() > maxFileBytes {
		return unusable(fmt.Errorf("larger than %d bytes", maxFileBytes))
	}
	file, err := os.Open(path)
	if err != nil {
		return unusable(err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return unusable(err)
	}
	if len(data) > maxFileBytes {
		return unusable(fmt.Errorf("larger than %d bytes", maxFileBytes))
	}
	return snapshot{state: fileFound, data: data}
}

// create writes content to a file that does not exist yet. If it exists the
// error matches fs.ErrExist and the file is untouched, so of any number of
// first visitors exactly one succeeds.
func (f *passwordFile) create(content []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, err := os.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, passwordFilePerm)
	if err != nil {
		return fmt.Errorf("admin password: create %s: %w", f.path, err)
	}
	_, writeErr := file.Write(content)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(f.path)
		return fmt.Errorf("admin password: write %s: %w", f.path, err)
	}
	return nil
}

// replace swaps in content if the file still holds expect, and returns
// errChanged otherwise. The new file takes the old one's place in one step, so
// a reader sees one or the other.
func (f *passwordFile) replace(expect, content []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	current := readSnapshot(f.path)
	if current.state != fileFound || !bytes.Equal(current.data, expect) {
		return errChanged
	}
	return writeAtomic(f.path, content)
}

// writeAtomic writes content to a temporary file next to path, then renames it
// over path.
func writeAtomic(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".admin-password-*.tmp")
	if err != nil {
		return fmt.Errorf("admin password: write %s: %w", path, err)
	}
	name := tmp.Name()
	_, writeErr := tmp.Write(content)
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("admin password: write %s: %w", path, err)
	}
	if err := os.Chmod(name, passwordFilePerm); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("admin password: write %s: %w", path, err)
	}
	if err := clearDirectory(path); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("admin password: replace %s: %w", path, err)
	}
	return nil
}

// clearDirectory removes a directory at path, because a file cannot be renamed
// over one. Only an empty directory goes, as with RemovePassword: what holds
// files is not ours to delete, and the error says so. Anything else at the path,
// a link or a FIFO included, is left to the rename, which replaces it without
// touching what it pointed at.
//
// A server treats a directory there as a password it cannot use and keeps setup
// closed, so the path is empty only from this removal to the rename that
// follows it. A visitor who chose a password in that instant would have it
// replaced at once, and their session ended, by the password being written.
func clearDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removeError(path, err)
	}
	return nil
}

// removeError words the failure to remove path. The error os.Remove returns
// already names the path, so only its cause is kept, or the path is said twice.
func removeError(path string, err error) error {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return fmt.Errorf("admin password: remove %s: %w", path, err)
}
