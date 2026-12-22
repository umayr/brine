package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	put(t, filepath.Join(dir, name), content)
}

// cloned makes a bare remote holding compose.pkl, gone.pkl and .gitignore, and
// a checkout of it.
func cloned(t *testing.T) (remote, dir, branch string) {
	t.Helper()
	remote = filepath.Join(t.TempDir(), "remote.git")
	gitCmd(t, "", "init", "--quiet", "--bare", remote)
	source := repo(t)
	write(t, source, "compose.pkl", "one\n")
	write(t, source, "gone.pkl", "gone\n")
	write(t, source, ".gitignore", "ignored.pkl\n")
	gitCmd(t, source, "add", ".")
	gitCmd(t, source, "commit", "--quiet", "-m", "seed")
	branch = strings.TrimSpace(gitCmd(t, source, "branch", "--show-current"))
	gitCmd(t, source, "push", "--quiet", remote, branch)
	gitCmd(t, remote, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	dir = filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", "--quiet", remote, dir)
	return remote, dir, branch
}

// edit changes a tracked file, deletes another, and adds files of which only
// new.pkl was made by the editor.
func edit(t *testing.T, dir string) (editor []string) {
	t.Helper()
	write(t, dir, "compose.pkl", "two\n")
	if err := os.Remove(filepath.Join(dir, "gone.pkl")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "new.pkl", "new\n")
	write(t, dir, "ignored.pkl", "ignored\n")
	write(t, dir, "data.db", "a container's\n")
	return []string{"new.pkl", "ignored.pkl", "compose.pkl", "never-made.pkl"}
}

func state(t *testing.T, dir string) string {
	t.Helper()
	return gitCmd(t, dir, "rev-parse", "HEAD") + gitCmd(t, dir, "ls-files", "--stage") + gitCmd(t, dir, "status", "--porcelain", "--ignored")
}

func TestCommitAndPushTakesExactlyWhatWasReviewed(t *testing.T) {
	ctx, r := context.Background(), New()
	remote, dir, branch := cloned(t)
	editor := edit(t, dir)
	before := state(t, dir)

	review, err := r.ReviewCommit(ctx, dir, branch, editor)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{{"changed", "compose.pkl"}, {"deleted", "gone.pkl"}, {"new", "new.pkl"}}
	if !reflect.DeepEqual(review.Files, want) || review.Secrets != nil {
		t.Fatalf("review = %+v", review)
	}
	if state(t, dir) != before {
		t.Fatal("review changed the checkout")
	}

	// A file that changed since the review refuses, a new one included.
	for _, name := range []string{"compose.pkl", "new.pkl"} {
		write(t, dir, name, "later\n")
		if err := r.CommitAndPush(ctx, dir, branch, review.Token, "m", editor, &bytes.Buffer{}); !errors.Is(err, ErrReviewStale) {
			t.Fatalf("%s changed: %v", name, err)
		}
		if review, err = r.ReviewCommit(ctx, dir, branch, editor); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := r.CommitAndPush(ctx, dir, branch, review.Token, "my edit", editor, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if got := gitCmd(t, remote, "log", "-1", "--pretty=%s", branch); strings.TrimSpace(got) != "my edit" {
		t.Fatalf("message = %q", got)
	}
	if got := gitCmd(t, remote, "ls-tree", "--name-only", branch); got != ".gitignore\ncompose.pkl\nfile\nnew.pkl\n" {
		t.Fatalf("remote files = %q", got)
	}
	if got := gitCmd(t, dir, "status", "--porcelain"); got != "?? data.db\n" {
		t.Fatalf("status = %q", got)
	}
	files, commits, err := r.Outgoing(ctx, dir, branch, editor)
	if err != nil || len(files) != 0 || commits != 0 {
		t.Fatalf("outgoing = %v %d %v", files, commits, err)
	}
}

func TestCommitAndPushLeavesTheFilesWhenTheRemoteMoved(t *testing.T) {
	ctx, r := context.Background(), New()
	remote, dir, branch := cloned(t)
	editor := edit(t, dir)
	other := filepath.Join(t.TempDir(), "other")
	gitCmd(t, "", "clone", "--quiet", remote, other)
	write(t, other, "elsewhere", "x")
	gitCmd(t, other, "add", "elsewhere")
	gitCmd(t, other, "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "--quiet", "-m", "theirs")
	gitCmd(t, other, "push", "--quiet")
	theirs := gitCmd(t, remote, "rev-parse", branch)

	review, err := r.ReviewCommit(ctx, dir, branch, editor)
	if err != nil {
		t.Fatal(err)
	}
	before := state(t, dir)
	err = r.CommitAndPush(ctx, dir, branch, review.Token, "m", editor, &bytes.Buffer{})
	if err == nil || errors.Is(err, ErrPushUnknown) || !strings.Contains(err.Error(), "Pull first") {
		t.Fatalf("err = %v", err)
	}
	if state(t, dir) != before || gitCmd(t, remote, "rev-parse", branch) != theirs {
		t.Fatal("a refused push changed the checkout or the remote")
	}
}

func TestCommitAndPushKeepsTheCommitWhenTheOutcomeIsUnknown(t *testing.T) {
	ctx, r := context.Background(), New()
	_, dir, branch := cloned(t)
	editor := edit(t, dir)
	// The remote reads as usual, and its receiving end dies without an answer.
	gitCmd(t, dir, "config", "remote.origin.receivepack", "false")

	review, err := r.ReviewCommit(ctx, dir, branch, editor)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CommitAndPush(ctx, dir, branch, review.Token, "m", editor, &bytes.Buffer{}); !errors.Is(err, ErrPushUnknown) {
		t.Fatalf("err = %v", err)
	}
	files, commits, err := r.Outgoing(ctx, dir, branch, editor)
	if err != nil || len(files) != 0 || commits != 1 {
		t.Fatalf("outgoing = %v %d %v", files, commits, err)
	}
}

func TestCommitAndPushRefusesSecretsByName(t *testing.T) {
	ctx, r := context.Background(), New()
	remote, dir, branch := cloned(t)
	write(t, dir, "compose.pkl", "two\n")
	write(t, dir, ".env", "A=synthetic\n")
	gitCmd(t, dir, "add", ".env")
	before := state(t, dir)
	head := gitCmd(t, remote, "rev-parse", branch)

	review, err := r.ReviewCommit(ctx, dir, branch, nil)
	if err != nil || !reflect.DeepEqual(review.Secrets, []string{".env"}) {
		t.Fatalf("review = %+v %v", review, err)
	}
	err = r.CommitAndPush(ctx, dir, branch, review.Token, "m", nil, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("err = %v", err)
	}
	if state(t, dir) != before || gitCmd(t, remote, "rev-parse", branch) != head {
		t.Fatal("a refusal changed something")
	}
	for name, want := range map[string]bool{"a/tls.KEY": true, "id_ed25519": true, "prod.env": true, ".env.example": false, "id_rsa.pub": false, "compose.pkl": false, "environment.pkl": false} {
		if looksSecret(name) != want {
			t.Errorf("looksSecret(%q) = %v", name, !want)
		}
	}
}
