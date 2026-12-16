package targetregistry

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFIFOStorageDoesNotBlock(t *testing.T) {
	r := registry(t)
	if err := unix.Mkfifo(filepath.Join(r.dir, "targets.json"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.List(); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FIFO open blocked")
	}
}
