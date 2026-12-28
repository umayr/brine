//go:build unix

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSetVariables(t *testing.T) {
	file := func(value string) string {
		path := filepath.Join(t.TempDir(), "s")
		if err := os.WriteFile(path, []byte(value), 0o400); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for value, want := range map[string]string{"v": "v", "v\n": "v", "v\n\n": "v\n", "v\r\n": "v\r", " a=b ": " a=b "} {
		t.Setenv("HELPER_TEST", "from before")
		argv, err := setVariables([]string{"HELPER_TEST=db=" + file(value), "--", "app", "--", "x"})
		if err != nil || !slices.Equal(argv, []string{"app", "--", "x"}) || os.Getenv("HELPER_TEST") != want {
			t.Errorf("%q: %q %q %v", value, os.Getenv("HELPER_TEST"), argv, err)
		}
	}
	gone := filepath.Join(t.TempDir(), "gone")
	for name, args := range map[string][]string{
		"secret db: cannot read " + gone: {"V=db=" + gone, "--", "app"},
		"secret db holds a NUL byte":     {"V=db=" + file("hidden\x00"), "--", "app"},
		"no command":                     {"V=db=" + file("hidden"), "--"},
		"does not name":                  {"V=db", "--", "app"},
	} {
		_, err := setVariables(args)
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
