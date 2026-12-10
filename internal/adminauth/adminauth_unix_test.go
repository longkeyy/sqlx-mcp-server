//go:build unix

package adminauth

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A FIFO at the token path would block the read, and with it the start,
// until something writes to it.
func TestLoadRefusesATokenPathThatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Load("", dir)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("Load with a FIFO as the token file: %v; want an error naming it", err)
		}
	case <-time.After(5 * time.Second):
		// Unblock the reader so the test can finish.
		if writer, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_ = writer.Close()
		}
		<-done
		t.Fatal("Load blocked on a FIFO at the token path")
	}
}
