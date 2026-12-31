package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A dry run writes nothing: lock says where it would write, and what cannot
// say what it would do is refused before it does anything.
func TestDryRunWritesNothing(t *testing.T) {
	// Should a command stop refusing, it must reach no engine of this machine.
	t.Setenv("DOCKER_HOST", "unix:///nonexistent")
	t.Setenv("CONTAINER_HOST", "unix:///nonexistent")
	dir := t.TempDir()
	recipe := filepath.Join(dir, "compose.pkl")
	// Pinned by digest, so that no registry is asked.
	if err := os.WriteFile(recipe, []byte(`amends "dill:schema"

name = "app"
services { ["web"] { image = "docker.io/library/busybox@sha256:`+strings.Repeat("a", 64)+`" } }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-f", recipe, "--dry-run", "lock"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"cp", "web:/data", filepath.Join(dir, "data")},
		{"exec", "web", "true"},
		{"diagnostics", "--output", filepath.Join(dir, "bundle.tar.gz")},
		{"secrets", "write", "-p", "app", "--name", "db", "--uid", "0", "--gid", "0", "--mode", "0400", "--secrets-dir", filepath.Join(dir, "secrets")},
		{"secrets", "remove", "-p", "app", "--name", "db", "--secrets-dir", filepath.Join(dir, "secrets")},
	} {
		err := run(append([]string{"-f", recipe, "--dry-run"}, args...))
		if usage := (usageError{}); !errors.As(err, &usage) || !strings.Contains(usage.msg, "--dry-run") {
			t.Errorf("%s: %v", args[0], err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"compose.pkl"}) {
		t.Errorf("the folder has %v", names)
	}
}
