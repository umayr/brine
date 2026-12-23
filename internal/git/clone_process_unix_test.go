//go:build linux || darwin

package git

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const noisyCloneOutput = `printf 'synthetic clone stdout\n'
printf 'synthetic clone stderr\n' >&2
head -c 1048576 /dev/zero
head -c 1048576 /dev/zero >&2
`

func TestCloneDiscardsNoisyFailureOutput(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+noisyCloneOutput+"exit 42\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := (&Runner{Binary: bin}).Clone(ctx, "synthetic", "main", filepath.Join(dir, "repo"))
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("clone did not preserve exit code 42: %T", err)
	}
	if len(err.Error()) > 256 || strings.Contains(err.Error(), "synthetic clone") {
		t.Fatal("clone returned subprocess output")
	}
}

func TestCloneCancelsNoisyProcessGroup(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "git")
	pipe, opened := signal(t)
	// The helper inherits the pipe, so its end says the helper is gone too.
	script := "#!/bin/sh\n" + noisyCloneOutput + "exec 3>'" + pipe + "'\nsleep 600 &\necho ready >&3\nwait\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- (&Runner{Binary: bin}).Clone(ctx, "synthetic", "main", filepath.Join(dir, "repo")) }()
	var ready *os.File
	select {
	case ready = <-opened:
	case err := <-done:
		t.Fatalf("clone exited before handshake: %v", err)
	case <-time.After(stuck):
		t.Fatal("helper did not start")
	}
	defer ready.Close()
	if _, err := io.ReadFull(ready, make([]byte, len("ready\n"))); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation: %T", err)
		}
		if len(err.Error()) > 256 || strings.Contains(err.Error(), "synthetic clone") {
			t.Fatal("clone returned subprocess output after cancellation")
		}
	case <-time.After(stuck):
		t.Fatal("clone did not terminate")
	}
	gone(t, ready)
}
