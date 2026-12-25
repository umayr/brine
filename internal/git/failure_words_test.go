//go:build linux || darwin

package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failing is a Git that does everything a checkout needs, except that its
// network commands fail with words.
func failing(t *testing.T, words string) *Runner {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \" $* \" in *\" clone \"*|*\" fetch \"*) echo " + quote(words) + " >&2; exit 128;; esac\nexec git \"$@\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", os.Getenv("PATH"))
	return &Runner{Binary: bin}
}

// An expired or missing token says that signing in failed, for a pull and for
// creating a stack.
func TestRefusedSignInIsNamed(t *testing.T) {
	for _, words := range []string{
		"fatal: Authentication failed for 'https://git.example.com/a.git/'",
		"fatal: could not read Username for 'https://git.example.com': terminal prompts disabled",
		"git@git.example.com: Permission denied (publickey).",
		"fatal: unable to access 'https://git.example.com/a.git/': The requested URL returned error: 403",
	} {
		t.Run(words, func(t *testing.T) {
			r := failing(t, words)
			_, err := r.Pull(context.Background(), behind(t))
			if !errors.Is(err, ErrSignIn) {
				t.Fatalf("pull: %v", err)
			}
			err = r.Clone(context.Background(), "https://git.example.com/a.git", "main", filepath.Join(t.TempDir(), "c"))
			if !strings.Contains(CreateFailure(errors.Join(ErrClone, err)), "signing in") {
				t.Fatalf("create: %q", CreateFailure(err))
			}
		})
	}
}

func TestDeletedBranchAndEmptyRepositoryAreNamed(t *testing.T) {
	clone := behind(t)
	origin := strings.TrimPrefix(strings.TrimSpace(gitCmd(t, clone, "remote", "get-url", "origin")), "file://")
	branch := strings.TrimSpace(gitCmd(t, origin, "branch", "--show-current"))
	gitCmd(t, origin, "branch", "-m", "moved")
	if _, err := New().Pull(context.Background(), clone); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("deleted branch %s: %v", branch, err)
	}
	empty := t.TempDir()
	gitCmd(t, empty, "init", "--quiet", "--bare")
	err := New().Clone(context.Background(), "file://"+empty, "main", filepath.Join(t.TempDir(), "c"))
	if !errors.Is(err, ErrNoBranch) || !strings.Contains(CreateFailure(err), "empty repository") {
		t.Fatalf("empty repository: %v / %q", err, CreateFailure(err))
	}
}

// A host without Git is told that, not to check the URL.
func TestMissingGitIsNamed(t *testing.T) {
	r := &Runner{Binary: "git-that-is-not-installed"}
	err := r.Clone(context.Background(), "https://git.example.com/a.git", "main", filepath.Join(t.TempDir(), "c"))
	if !errors.Is(err, ErrNoGit) || CreateFailure(errors.Join(ErrClone, err)) != ErrNoGit.Error() {
		t.Fatalf("clone: %v", err)
	}
	if _, err := r.Pull(context.Background(), t.TempDir()); !errors.Is(err, ErrNoGit) {
		t.Fatalf("pull: %v", err)
	}
}
