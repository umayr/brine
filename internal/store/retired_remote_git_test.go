package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func boundGitStack(t *testing.T, p RemoteGitPolicy) (*FSStore, RemoteGitPolicy) {
	t.Helper()
	st, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("config {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stack, err := st.CreateFromGit("app", &GitSource{URL: "https://example.invalid/app.git", Branch: "main"}, "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	p.Host, p.Target, p.Source = "edge", strings.Repeat("a", 64), stack.RemoteGitSource()
	if err := st.SwapRemoteGit("app", p.Source, nil, &p); err != nil {
		t.Fatal(err)
	}
	return st, p
}

// Releasing a binding to an old HTTPS target makes the stack ordinary again
// and keeps the binding, as it was, for its history.
func TestReleaseRemoteGitKeepsTheBinding(t *testing.T) {
	commit := strings.Repeat("1", 40)
	st, p := boundGitStack(t, RemoteGitPolicy{Enabled: true, Phase: "succeeded", Commit: commit, Seen: commit})
	// An enabled binding protects the stack.
	if err := st.Delete("app"); !errors.Is(err, ErrRemoteGit) {
		t.Fatalf("delete while bound: %v", err)
	}
	changed := p
	changed.Phase = "ready"
	if err := st.ReleaseRemoteGit("app", changed); !errors.Is(err, ErrRemoteGit) {
		t.Fatalf("a binding other than the one reviewed was released: %v", err)
	}
	if err := st.ReleaseRemoteGit("app", p); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get("app")
	if err != nil || got.RemoteGit != nil || got.RetiredRemoteGit == nil || *got.RetiredRemoteGit != p {
		t.Fatalf("%+v %v", got, err)
	}
	if err := st.ReleaseRemoteGit("app", p); !errors.Is(err, ErrRemoteGit) {
		t.Fatal("released twice")
	}
	if err := st.Delete("app"); err != nil {
		t.Fatalf("the released stack is still protected: %v", err)
	}
}

func TestReleaseRemoteGitKeepsAnUnfinishedRequest(t *testing.T) {
	commit := strings.Repeat("1", 40)
	for name, p := range map[string]RemoteGitPolicy{
		"pending": {Enabled: true, Phase: "pending", Commit: commit, Seen: commit, Request: strings.Repeat("2", 32)},
		"sync":    {Phase: "blocked", Reason: "source-sync-unconfirmed", SourceSync: strings.Repeat("3", 32)},
	} {
		t.Run(name, func(t *testing.T) {
			st, bound := boundGitStack(t, p)
			if err := st.ReleaseRemoteGit("app", bound); !errors.Is(err, ErrRemoteGit) {
				t.Fatalf("released: %v", err)
			}
			if got, _ := st.Get("app"); got.RemoteGit == nil {
				t.Fatal("binding lost")
			}
		})
	}
}
