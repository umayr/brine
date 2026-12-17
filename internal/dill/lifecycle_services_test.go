package dill

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill/dilltest"
)

func serviceRunner(t *testing.T) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "dill")
	log := filepath.Join(dir, "calls")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\n"+dilltest.Operation+"\n[ \"$1\" = operation ] && op_result succeeded complete\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(bin)
	r.Engine = "docker"
	r.Socket = "/synthetic/target.sock"
	r.ResolveStack = func(string) (string, error) { return "alias", nil }
	return r, log
}

func TestLifecycleServiceSelection(t *testing.T) {
	r, log := serviceRunner(t)
	ctx, path := context.Background(), "/workspace/alias.pkl"
	for _, f := range []func() error{
		func() error { return r.Start(ctx, path, io.Discard, "web") },
		func() error { return r.Restart(ctx, path, io.Discard, "web") },
		func() error { return r.Stop(ctx, path, io.Discard, "web") },
		func() error { return r.Start(ctx, path, io.Discard) },
	} {
		if err := f(); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("calls: %q", lines)
	}
	for i, action := range []string{"start", "restart", "stop"} {
		if !strings.HasPrefix(lines[i], "operation "+action+" ") || !strings.HasSuffix(lines[i], " web") || strings.Contains(lines[i], "--no-deps") || !strings.Contains(lines[i], "-p alias") {
			t.Fatalf("%s argv: %q", action, lines[i])
		}
	}
	// Label-only cleanup cannot select services; a scoped stop must use the config.
	if !strings.Contains(lines[2], "-f "+path+" ") || strings.Contains(lines[2], "unavailable-config") {
		t.Fatalf("scoped stop must evaluate the stack config: %q", lines[2])
	}
	if !strings.HasPrefix(lines[3], "operation start ") || strings.Contains(lines[3], " web") {
		t.Fatalf("whole-stack start changed: %q", lines[3])
	}
}

func TestLifecycleRejectsUnsafeServiceNames(t *testing.T) {
	r, log := serviceRunner(t)
	for _, name := range []string{"", "--all", "-x", "a b", "a/b", strings.Repeat("a", 64)} {
		if err := r.Restart(context.Background(), "/workspace/alias.pkl", io.Discard, name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("Dill ran for an invalid service")
	}
}
