package store

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func replaceRig(t *testing.T) (*FSStore, string, func(map[string]string)) {
	t.Helper()
	data := t.TempDir()
	s, err := newNameStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("app", "// main"); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(data, "stacks", "app")
	return s, folder, func(want map[string]string) {
		t.Helper()
		if got, err := s.Source("app"); err != nil || !maps.Equal(got, want) {
			t.Fatalf("%q, %v", got, err)
		}
	}
}

func TestReplaceFiles(t *testing.T) {
	s, folder, holds := replaceRig(t)
	// A module below the top level comes from outside Brine.
	if err := os.MkdirAll(filepath.Join(folder, "lib"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"lib/net.pkl": "// net", "data.db": "not source"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.Source("app")
	if err != nil {
		t.Fatal(err)
	}
	second := map[string]string{"other.pkl": "// other", "PklProject": "// project", "conf/nginx.conf": "listen 80;", "logo.bin": "\x00\xff", "lib/dns.pkl": "// dns"}
	for range 2 {
		if err := s.ReplaceFiles("app", "other.pkl", second); err != nil {
			t.Fatal(err)
		}
		holds(second)
		if st, _ := s.Get("app"); st.Entrypoint != "other.pkl" || filepath.Base(st.PklPath) != "other.pkl" {
			t.Fatalf("%+v", st)
		}
		if err := s.ReplaceFiles("app", "compose.pkl", first); err != nil {
			t.Fatal(err)
		}
		holds(first)
	}
	if b, err := os.ReadFile(filepath.Join(folder, "data.db")); err != nil || string(b) != "not source" {
		t.Fatalf("%q, %v", b, err)
	}
}

func TestReplaceFilesPutsBack(t *testing.T) {
	s, folder, holds := replaceRig(t)
	if err := s.WriteFile("app", "app.env", "A=1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "zz.db"), []byte("a container's"), 0o600); err != nil {
		t.Fatal(err)
	}
	was, _ := s.Source("app")
	for why, files := range map[string]map[string]string{
		"not one of its files": {"compose.pkl": "// new", "a.pkl": "// a", "zz.db": "mine"},
		"plain name":           {"compose.pkl": "// new", "a.pkl": "// a", "z/../../x": "mine"},
		"nested module path":   {"compose.pkl": "// new", "a.pkl": "// a", "z/../x.pkl": "mine"},
		"MiB":                  {"compose.pkl": "// new", "a.pkl": "// a", "big.txt": strings.Repeat("x", maxSourceSize)},
		"entrypoint":           {"a.pkl": "// a"},
	} {
		err := s.ReplaceFiles("app", "compose.pkl", files)
		if err == nil || !strings.Contains(err.Error(), why) || errors.Is(err, ErrPartlyReplaced) {
			t.Errorf("%s: %v", why, err)
		}
		holds(was)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "zz.db")); string(b) != "a container's" {
		t.Fatalf("%q", b)
	}
}

// A restore holds the stack as an agent's draft does, and says which it was.
func TestMarkRestored(t *testing.T) {
	s, _, _ := replaceRig(t)
	marks := func(unseen, restored bool) {
		t.Helper()
		u, err := s.AgentUnseen("app")
		r, e := s.SourceRestored("app")
		if err != nil || e != nil || u != unseen || r != restored {
			t.Fatalf("unseen %v, restored %v, %v, %v", u, r, err, e)
		}
	}
	before, _ := s.SourceDigest("app")
	if err := errors.Join(s.WriteFile("app", "compose.pkl", "// old"), s.MarkRestored("app", before)); err != nil {
		t.Fatal(err)
	}
	marks(true, true)
	if err := s.WriteFile("app", "compose.pkl", "// main"); err != nil {
		t.Fatal(err)
	}
	marks(false, true)
	if err := errors.Join(s.WriteFile("app", "compose.pkl", "// agent"), s.MarkAgentSource("app", "")); err != nil {
		t.Fatal(err)
	}
	marks(true, false)
	if err := s.MarkRestored("app", before); err != nil {
		t.Fatal(err)
	}
	marks(true, false)
}
