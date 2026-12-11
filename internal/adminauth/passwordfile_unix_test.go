//go:build unix

package adminauth

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO at the password path would block the read, and with it every
// request that checks a session, until something writes to it.
func TestReadDoesNotBlockOnAFifo(t *testing.T) {
	path := filepath.Join(t.TempDir(), PasswordFileName)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &passwordFile{path: path}
	done := make(chan snapshot, 1)
	go func() { done <- f.read() }()
	select {
	case snap := <-done:
		if snap.state != fileUnusable || snap.err == nil {
			t.Fatalf("read of a FIFO = %+v; want unusable", snap)
		}
	case <-time.After(5 * time.Second):
		// Unblock the reader so the test can finish.
		if writer, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_ = writer.Close()
		}
		<-done
		t.Fatal("read blocked on a FIFO at the password path")
	}
}
