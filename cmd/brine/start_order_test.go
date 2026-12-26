package main

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// Brine starts in this order: the data folder's lock, its sign-in, its stores,
// its own agent, the paired hosts, the port, and only then the server, which
// opens what works in the background. So with the port taken it ends with the
// earlier ones made and the server's never opened.
func TestBrineStartsInOrderAndTakesThePortBeforeTheServer(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	testutil.OK(t, err)
	defer taken.Close()
	_, port, err := net.SplitHostPort(taken.Addr().String())
	testutil.OK(t, err)

	root := privateDir(t)
	dir, binary := filepath.Join(root, "data"), filepath.Join(root, "brine")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	out, err := exec.CommandContext(ctx, binary, "--data-dir", dir, "--port", port, "--webhooks-enabled",
		"--engine-socket", "unix://"+filepath.Join(root, "no-engine.sock")).CombinedOutput()
	if err == nil {
		t.Fatalf("started on a taken port: %s", out)
	}

	rest := string(out)
	for _, said := range []string{"container engine socket access", "auth enabled", "Save these now", "own agent", "in use"} {
		_, after, found := strings.Cut(rest, said)
		if !found {
			t.Fatalf("%q is not said, or is said too early:\n%s", said, out)
		}
		rest = after
	}
	for name, made := range map[string]bool{"stacks": true, "recipes": true, "hosts/brine.key": true, "webhooks": false} {
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, fs.ErrNotExist) == made {
			t.Errorf("%s made: want %v, %v", name, made, err)
		}
	}
}
