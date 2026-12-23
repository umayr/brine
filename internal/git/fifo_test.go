//go:build linux || darwin

package git

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// stuck is only a test's guard against hanging: nothing is measured by it.
const stuck = time.Minute

// signal is a named pipe a fake Git writes to. The channel gives its read end
// once the script has opened it, and reading it ends when every process that
// holds it is gone.
func signal(t *testing.T) (string, <-chan *os.File) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signal")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := make(chan *os.File, 1)
	go func() {
		if f, err := os.Open(path); err == nil {
			opened <- f
		}
	}()
	// A test that failed before the script ran leaves no reader waiting.
	t.Cleanup(func() {
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	return path, opened
}

// gone waits for the pipe's writers to end.
func gone(t *testing.T, r *os.File) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, r)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(stuck):
		t.Fatal("a process Git started outlived it")
	}
}
