package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMoveGitSource(t *testing.T) {
	dir := t.TempDir()
	s, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"app", "drafted"} {
		at := filepath.Join(dir, "stacks", name, "repo", "one")
		ok(os.MkdirAll(at, 0o700))
		ok(os.WriteFile(filepath.Join(at, "compose.pkl"), []byte("a"), 0o600))
		_, err := s.CreateFromGit(StackID(name), "", name, &GitSource{URL: "https://a.example.invalid/x.git", Branch: "main", Folder: "one", Repository: "x", ReadOnly: true, AutoDeploy: true}, "")
		ok(err)
	}
	ok(s.MarkAgentSource("drafted", ""))
	to := GitSource{URL: "https://b.example.invalid/y.git", Branch: "next", Folder: "two", Repository: "x", PollInterval: "9m", Submodules: true}
	for range 2 { // as after a crash
		ok(s.MoveGitSource("app", to, nil))
		ok(s.MoveGitSource("drafted", to, nil))
	}
	want := to
	want.ReadOnly, want.AutoDeploy = true, true
	st, err := s.Get("app")
	ok(err)
	if *st.Git != want {
		t.Fatalf("%+v", st.Git)
	}
	held := func(name string, unseen, moved bool) {
		t.Helper()
		u, err := s.AgentUnseen(StackID(name))
		ok(err)
		m, err := s.SourceMoved(StackID(name))
		ok(err)
		if u != unseen || m != moved {
			t.Fatal(name, u, m)
		}
	}
	held("app", true, true)
	held("drafted", true, false) // an agent's text is what it says
	ok(s.AgentSourceSeen("app", time.Now().Add(time.Second)))
	held("app", false, false)
	ok(s.MarkAgentSource("app", ""))
	held("app", true, false)

	// The same files change nothing about who holds it.
	same := &SameFiles{Commit: "b", Earlier: []string{"a"}}
	ok(s.MoveGitSource("app", to, same))
	held("app", true, false)
	ok(s.AgentSourceSeen("app", time.Now().Add(time.Second)))
	ok(s.MoveGitSource("app", to, same))
	held("app", false, false)
	if st, err = s.Get("app"); err != nil || !st.AtCommit("a", "b") || !st.AtCommit("c", "c") || st.AtCommit("a", "c") || st.AtCommit("c", "b") {
		t.Fatal(st, err)
	}
	ok(s.MoveGitSource("app", to, nil))
	held("app", true, true)
	if st, err = s.Get("app"); err != nil || st.AtCommit("a", "b") {
		t.Fatal(st, err)
	}

	ok(s.SetPollInterval("app", "3m"))
	if st, err = s.Get("app"); err != nil || st.Git.PollInterval != "3m" {
		t.Fatal(st.Git, err)
	}
	_, err = s.Create("own", "a")
	ok(err)
	other := to
	other.Repository = "another"
	outside := to
	outside.Folder = "../out"
	for name, err := range map[string]error{
		"a workspace stack": s.MoveGitSource("own", to, nil), "its interval": s.SetPollInterval("own", "3m"), "no stack": s.MoveGitSource("none", to, nil),
		"another repository's": s.MoveGitSource("app", other, nil), "a folder outside": s.MoveGitSource("app", outside, nil),
	} {
		if err == nil {
			t.Error("moved", name)
		}
	}
}
