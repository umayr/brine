//go:build linux || darwin

package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A server that never answers leaves Git's helper holding the output pipes.
// The time limit stops the helper too, so the pull returns.
func TestTimeLimitStopsGitHelpers(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 60 &\nwait\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (&Runner{Binary: bin}).Pull(ctx, t.TempDir()); err == nil {
		t.Fatal("a pull that never ended succeeded")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the pull outlived its time limit by %s", took)
	}
}
