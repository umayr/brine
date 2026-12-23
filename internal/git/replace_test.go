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

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// rewritten is a shallow checkout whose remote replaced its only commit, and
// the remote's folder.
func rewritten(t *testing.T) (clone, origin string) {
	t.Helper()
	clone = behind(t)
	origin = strings.TrimPrefix(strings.TrimSpace(gitCmd(t, clone, "remote", "get-url", "origin")), "file://")
	gitCmd(t, origin, "checkout", "--quiet", "--orphan", "squashed")
	put(t, filepath.Join(origin, "file"), "squashed")
	gitCmd(t, origin, "commit", "--quiet", "-am", "squashed")
	gitCmd(t, origin, "branch", "-M", strings.TrimSpace(gitCmd(t, clone, "branch", "--show-current")))
	return clone, origin
}

func branchOf(t *testing.T, dir string) string {
	return strings.TrimSpace(gitCmd(t, dir, "branch", "--show-current"))
}

func TestRewrittenHistoryIsNamedAndTakenOnlyAfterReview(t *testing.T) {
	clone, origin := rewritten(t)
	ctx, r, branch := context.Background(), New(), branchOf(t, clone)
	old := strings.TrimSpace(gitCmd(t, clone, "rev-parse", "HEAD"))
	for range 2 { // It stays named once the remote's commits are fetched.
		if _, err := r.Pull(ctx, clone); !errors.Is(err, ErrDiverged) {
			t.Fatalf("pull: %v", err)
		}
	}
	put(t, filepath.Join(clone, "file"), "edited here")
	put(t, filepath.Join(clone, "data", "db"), "untracked")
	review, err := r.ReviewRemote(ctx, clone, branch)
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Commits) != 1 || !strings.HasSuffix(review.Commits[0], " initial") || len(review.Changes) != 1 || !strings.Contains(review.Changes[0], "file") {
		t.Fatalf("review: %+v", review)
	}
	if read(t, filepath.Join(clone, "file")) != "edited here" {
		t.Fatal("the review changed the checkout")
	}
	// What was not reviewed is not thrown away.
	put(t, filepath.Join(clone, "file"), "edited again")
	if _, err := r.UseRemote(ctx, clone, branch, review.Token, nil); !errors.Is(err, ErrReviewStale) {
		t.Fatalf("stale review: %v", err)
	}
	if read(t, filepath.Join(clone, "file")) != "edited again" {
		t.Fatal("a stale review changed the checkout")
	}
	if review, err = r.ReviewRemote(ctx, clone, branch); err != nil {
		t.Fatal(err)
	}
	// A refusal just before the change leaves everything.
	stop := errors.New("stop")
	if _, err := r.UseRemote(ctx, clone, branch, review.Token, func() error { return stop }); !errors.Is(err, stop) || read(t, filepath.Join(clone, "file")) != "edited again" {
		t.Fatalf("refusal: %v", err)
	}
	commit, err := r.UseRemote(ctx, clone, branch, review.Token, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(gitCmd(t, origin, "rev-parse", "--short", "HEAD")); commit != want || read(t, filepath.Join(clone, "file")) != "squashed" || read(t, filepath.Join(clone, "data", "db")) != "untracked" {
		t.Fatalf("commit %s, want %s; file %q", commit, want, read(t, filepath.Join(clone, "file")))
	}
	kept := strings.TrimSpace(gitCmd(t, clone, "for-each-ref", "--format=%(refname)", "refs/brine/replaced"))
	if gitCmd(t, clone, "show", kept+":file") != "edited again" || !strings.Contains(gitCmd(t, clone, "rev-list", kept), old) {
		t.Fatalf("the old commit and changes are not kept under %q", kept)
	}
	if changed, err := r.Pull(ctx, clone); err != nil || changed {
		t.Fatalf("pull afterwards: %v %v", changed, err)
	}
}

// An untracked or ignored file where the remote has one refuses the whole step.
func TestUseRemoteRefusesAFileInTheWay(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, clone string){
		"ignored":   func(t *testing.T, clone string) { put(t, filepath.Join(clone, ".git", "info", "exclude"), "data/\n") },
		"untracked": func(*testing.T, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			clone, origin := rewritten(t)
			put(t, filepath.Join(origin, "data", "db"), "from the remote")
			gitCmd(t, origin, "add", "data")
			gitCmd(t, origin, "commit", "--quiet", "-m", "data")
			setup(t, clone)
			put(t, filepath.Join(clone, "data", "db"), "mine")
			head := gitCmd(t, clone, "rev-parse", "HEAD")
			_, err := New().ReviewRemote(context.Background(), clone, branchOf(t, clone))
			if err == nil || !strings.Contains(err.Error(), "data/db") {
				t.Fatalf("review: %v", err)
			}
			if read(t, filepath.Join(clone, "data", "db")) != "mine" || gitCmd(t, clone, "rev-parse", "HEAD") != head {
				t.Fatal("the checkout changed")
			}
		})
	}
	// Also a link in the way of a folder, which Git would replace.
	clone, origin := rewritten(t)
	put(t, filepath.Join(origin, "data", "db"), "from the remote")
	gitCmd(t, origin, "add", "data")
	gitCmd(t, origin, "commit", "--quiet", "-m", "data")
	if err := os.Symlink(t.TempDir(), filepath.Join(clone, "data")); err != nil {
		t.Fatal(err)
	}
	if _, err := New().ReviewRemote(context.Background(), clone, branchOf(t, clone)); err == nil {
		t.Fatal("a link was not in the way")
	}
}
