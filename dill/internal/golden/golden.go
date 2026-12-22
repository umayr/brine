// Package golden checks machine outputs against the fixtures consumers vendor
// from testdata/golden. Only tests import it.
//
// UPDATE_GOLDEN=1 rewrites the fixtures from the current encoders.
package golden

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Set is one directory of testdata/golden, produced by exactly one test.
type Set struct {
	t       testing.TB
	dir     string
	checked map[string]bool
}

// Open selects a set. The test fails if the directory holds a fixture it did
// not check, so a fixture cannot outlive the code that produces it.
func Open(t testing.TB, name string) *Set {
	t.Helper()
	s := &Set{t: t, dir: filepath.Join(Root(t), "testdata", "golden", name), checked: map[string]bool{}}
	t.Cleanup(func() {
		if t.Failed() || t.Skipped() {
			return
		}
		entries, err := os.ReadDir(s.dir)
		if err != nil {
			t.Error(err)
		}
		for _, entry := range entries {
			if !s.checked[entry.Name()] {
				t.Errorf("golden %s/%s is not produced by any check", name, entry.Name())
			}
		}
	})
	return s
}

// Check compares an encoder's exact bytes with the named fixture.
func (s *Set) Check(name string, got []byte) {
	s.t.Helper()
	if s.checked[name] {
		s.t.Fatalf("golden %s checked twice", name)
	}
	s.checked[name] = true
	path := filepath.Join(s.dir, name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(s.dir, 0o755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			s.t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		s.t.Errorf("%v (UPDATE_GOLDEN=1 writes it)", err)
		return
	}
	if !bytes.Equal(got, want) {
		s.t.Errorf("golden %s differs (UPDATE_GOLDEN=1 rewrites it)\n got: %s\nwant: %s", name, got, want)
	}
}

// Pin replaces the string value of every member called key, for the clock and
// random values an encoder cannot be handed. Call it on real output only.
func Pin(body []byte, key, value string) []byte {
	member := regexp.MustCompile(`("` + regexp.QuoteMeta(key) + `": ?)"[^"]*"`)
	return member.ReplaceAll(body, []byte(`${1}"`+value+`"`))
}

// Root is the directory of Dill, which holds the schema.
func Root(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "dill.pkl")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("Dill root not found")
		}
		dir = parent
	}
}
