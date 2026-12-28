package store_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestValidateStackName(t *testing.T) {
	valid := []string{"a", "mystack", "my-stack_1", "a1", "0abc", strings.Repeat("a", 63)}
	for _, name := range valid {
		if err := store.ValidateStackName(name); err != nil {
			t.Errorf("ValidateStackName(%q) = %v, want nil", name, err)
		}
	}

	invalid := []string{
		"", "..", ".", "../escape", "a/b", `a\b`, "/abs", "./x",
		"-leading", "_leading", "has space", "semi;colon", "dots.are.bad",
		"MyApp", "A1", strings.Repeat("a", 64), // the agent would refuse to deploy these
	}
	for _, name := range invalid {
		if err := store.ValidateStackName(name); err == nil {
			t.Errorf("ValidateStackName(%q) = nil, want error", name)
		}
	}
}

// A stack is not made with a name the engines use, and one that has it is still
// there to read and remove.
func TestEngineNetworkNames(t *testing.T) {
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bridge", "default", "host", "none"} {
		if _, err := st.Create(name, "x = 1\n"); err == nil || !strings.Contains(err.Error(), "a network of their own") {
			t.Errorf("create %s: %v", name, err)
		}
		cloned := false
		if _, err := st.CreateGitAttempt(t.Context(), "", name, &store.GitSource{}, "", func(context.Context, string) error { cloned = true; return nil }); err == nil || cloned {
			t.Errorf("create %s from Git: %v, cloned %v", name, err, cloned)
		}
	}
	if _, err := st.Create("web", "x = 1\n"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, "stacks", "web"), filepath.Join(dir, "stacks", "host")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update("host", "x = 2\n"); err != nil {
		t.Error("update:", err)
	}
	if list, err := st.List(); err != nil || len(list) != 1 {
		t.Error("list:", list, err)
	}
	if err := st.Delete("host"); err != nil {
		t.Error("delete:", err)
	}
}

func TestFSStore_RejectsTraversal(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	st, err := testutil.NewFSStore(dataDir)
	if err != nil {
		t.Fatalf("NewFSStore: %v", err)
	}

	for _, name := range []string{"../escape", "../../escape", "..", "a/b", "/tmp/escape"} {
		if _, err := st.Create(name, "x\n"); err == nil {
			t.Errorf("Create(%q) = nil error, want rejection", name)
		}
		if _, err := st.RepoDir(store.StackID(name)); err == nil {
			t.Errorf("RepoDir(%q) = nil error, want rejection", name)
		}
		if _, err := st.Get(store.StackID(name)); err == nil {
			t.Errorf("Get(%q) = nil error, want rejection", name)
		}
		if err := st.Delete(store.StackID(name)); err == nil {
			t.Errorf("Delete(%q) = nil error, want rejection", name)
		}
	}

	// Nothing may be written outside data/stacks.
	outside := filepath.Join(root, "escape")
	if _, err := os.Stat(outside); !os.IsNotExist(err) {
		t.Fatalf("traversal created %s outside the data dir", outside)
	}

	// A valid stack must still work.
	if _, err := st.Create("good-stack", "x\n"); err != nil {
		t.Fatalf("Create(valid) failed: %v", err)
	}

	// Git folder and entrypoint are path boundaries too.
	repoDir, _ := st.RepoDir("git-stack")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &store.GitSource{URL: "https://example.com/r.git", Branch: "main", Folder: "../../etc"}
	if _, err := st.CreateFromGit("git-stack", "", "git-stack", src, "compose.pkl"); err == nil {
		t.Error("CreateFromGit with traversal folder = nil error, want rejection")
	}
	src.Folder = ""
	if _, err := st.CreateFromGit("git-stack", "", "git-stack", src, "../../../etc/passwd.pkl"); err == nil {
		t.Error("CreateFromGit with traversal entrypoint = nil error, want rejection")
	}
	if _, err := st.CreateFromGit("git-stack", "", "git-stack", src, "compose.pkl"); err != nil {
		t.Fatalf("CreateFromGit valid: %v", err)
	}
	if _, err := st.CreateFromGit("git-stack", "", "git-stack", &store.GitSource{URL: "u", Branch: "b", Folder: "/abs"}, "compose.pkl"); err == nil {
		t.Error("CreateFromGit with absolute folder = nil error, want rejection")
	}
}

func TestFSStore_PrivatePermissions(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := testutil.NewFSStore(dataDir)
	if err != nil {
		t.Fatalf("NewFSStore: %v", err)
	}
	if _, err := st.Create("priv", "secret = \"value\"\n"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	checks := []struct {
		path string
		want os.FileMode
	}{
		{dataDir, 0o700},
		{filepath.Join(dataDir, "stacks"), 0o700},
		{filepath.Join(dataDir, "stacks", "priv"), 0o700},
		{filepath.Join(dataDir, "stacks", "priv", "compose.pkl"), 0o600},
		{filepath.Join(dataDir, "stacks", "priv", "meta.json"), 0o600},
	}
	for _, c := range checks {
		info, err := os.Stat(c.path)
		if err != nil {
			t.Fatalf("stat %s: %v", c.path, err)
		}
		if got := info.Mode().Perm(); got != c.want {
			t.Errorf("%s mode = %o, want %o", c.path, got, c.want)
		}
	}
}

func TestFSRecipeStore_RejectsTraversal(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	rs, err := store.NewFSRecipeStore(dataDir)
	if err != nil {
		t.Fatalf("NewFSRecipeStore: %v", err)
	}
	for _, slug := range []string{"../escape", "..", "a/b", `a\b`} {
		if _, err := rs.Get(slug); err == nil {
			t.Errorf("Get(%q) = nil error, want rejection", slug)
		}
		if err := rs.Delete(slug); err == nil {
			t.Errorf("Delete(%q) = nil error, want rejection", slug)
		}
	}
}
