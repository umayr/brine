package git

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrConflict means a file changed in the repository since a change of it was
// made.
var ErrConflict = errors.New("a file of this change also changed in the repository. Nothing was pushed")

// Refused is a push the remote declined: it took nothing.
type Refused struct{ Why string }

func (e *Refused) Error() string { return "the remote refused the push: " + e.Why }

// Moved reports whether the branch has commits that were not fetched.
func (e *Refused) Moved() bool {
	return strings.Contains(e.Why, "fetch first") || strings.Contains(e.Why, "non-fast-forward")
}

// send pushes commit to branch at remote, never by force. *Refused and ErrSignIn
// mean that it did not arrive, and ErrPushUnknown that nobody knows.
func (r *Runner) send(ctx context.Context, repoDir, remote, commit, branch string, w io.Writer) error {
	var report bytes.Buffer
	out := &lockedWriter{w: io.MultiWriter(w, &report)}
	err := r.runWriter(ctx, repoDir, out, "push", "--porcelain", remote, commit+":refs/heads/"+branch)
	if err == nil {
		return nil
	}
	if why := refusal(report.String()); why != "" {
		return &Refused{why}
	}
	if errors.Is(err, ErrSignIn) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrPushUnknown, err)
}

// refusal is why `git push --porcelain` says the remote did not take a ref. A
// remote that went away before it answered has not refused.
func refusal(report string) string {
	for line := range strings.Lines(report) {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if why := fields[len(fields)-1]; fields[0] == "!" && !strings.HasPrefix(why, "[remote failure]") {
			return why
		}
	}
	return ""
}

// commitTree makes a commit of tree, as Brine where Git was told no author. Git
// would make one up from the names of the user and the machine.
func (r *Runner) commitTree(ctx context.Context, repoDir, tree, parent, message string) (string, error) {
	identity := []string{"--git-dir=.git", "-c", "user.useConfigOnly=true"}
	if _, err := r.output(ctx, repoDir, append(identity, "var", "GIT_COMMITTER_IDENT")...); err != nil {
		identity = append(identity, "-c", "user.name=Brine", "-c", "user.email=brine@localhost")
	}
	out, err := r.output(ctx, repoDir, append(identity, "commit-tree", tree, "-p", parent, "-m", message)...)
	return strings.TrimSpace(out), err
}

// FileChange is what one file is to become. Path is from the top of the
// repository, and Base the blob the change was made from, empty for a new file.
type FileChange struct {
	Path, Base, Text string
	Delete           bool
}

// FileDifference is a file as the repository has it and as PushFiles would leave
// it there. Conflict says that Before is not what the change was made from.
type FileDifference struct {
	Path, Before, After   string
	New, Delete, Conflict bool
}

// FilesReview is what PushFiles would commit. Files that the repository already
// holds as wanted are left out.
type FilesReview struct {
	Files []FileDifference
	// Token names what is shown. A commit that touches other files keeps it.
	Token      string
	head, tree string
}

// Conflict reports whether any file has one.
func (r *FilesReview) Conflict() bool {
	return slices.ContainsFunc(r.Files, func(f FileDifference) bool { return f.Conflict })
}

// Blob names what HEAD holds at path, or is empty where it holds nothing. What
// is not a plain file, such as a link, is an error.
func (r *Runner) Blob(ctx context.Context, repoDir, path string) (string, error) {
	_, blob, err := r.blobAt(ctx, repoDir, "HEAD", path)
	return blob, err
}

func (r *Runner) blobAt(ctx context.Context, repoDir, revision, path string) (mode, blob string, err error) {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "--literal-pathspecs", "ls-tree", "-z", revision, "--", path)
	if err != nil || out == "" {
		return "", "", err
	}
	// "<mode> <type> <object>\t<path>"
	meta, _, _ := strings.Cut(out, "\t")
	fields := strings.Fields(meta)
	if len(fields) != 3 || !strings.HasPrefix(fields[0], "100") {
		return "", "", fmt.Errorf("%s is not a plain file in the repository", path)
	}
	return fields[0], fields[2], nil
}

// Holds reports whether the checkout's branch holds commit, since the checkout
// was made.
func (r *Runner) Holds(ctx context.Context, repoDir, commit string) (bool, error) {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-list", "HEAD")
	return err == nil && slices.Contains(strings.Fields(out), commit), err
}

type envContextKey struct{}

// aside gives Git's commands an index and a store for new objects outside the
// checkout, which done removes. Whatever becomes of a commit made there, the
// checkout holds nothing of it.
func aside(ctx context.Context, repoDir string) (_ context.Context, dir string, done func(), err error) {
	objects, err := filepath.Abs(filepath.Join(repoDir, ".git", "objects"))
	if err != nil {
		return ctx, "", nil, err
	}
	if dir, err = os.MkdirTemp("", "brine-commit-"); err != nil {
		return ctx, "", nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	info := filepath.Join(dir, "objects", "info")
	if err = os.MkdirAll(info, 0o700); err == nil {
		err = os.WriteFile(filepath.Join(info, "alternates"), []byte(objects+"\n"), 0o600)
	}
	if err != nil {
		done()
		return ctx, "", nil, err
	}
	env := []string{"GIT_OBJECT_DIRECTORY=" + filepath.Join(dir, "objects"), "GIT_INDEX_FILE=" + filepath.Join(dir, "index")}
	return context.WithValue(ctx, envContextKey{}, env), dir, done, nil
}

// ReviewFiles reports what PushFiles would commit on the checkout's HEAD. The
// caller has fetched, and lets nothing else write in the checkout.
func (r *Runner) ReviewFiles(ctx context.Context, repoDir string, changes []FileChange) (*FilesReview, error) {
	ctx, dir, done, err := aside(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	defer done()
	return r.reviewFiles(ctx, repoDir, dir, changes)
}

func (r *Runner) reviewFiles(ctx context.Context, repoDir, dir string, changes []FileChange) (*FilesReview, error) {
	at := []string{"--git-dir=.git", "--work-tree=."}
	git := func(args ...string) (string, error) { return r.output(ctx, repoDir, append(at, args...)...) }
	head, err := r.HeadRef(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	if _, err := git("read-tree", head); err != nil {
		return nil, err
	}
	review := &FilesReview{head: head}
	named := sha256.New()
	for _, c := range changes {
		if looksSecret(c.Path) {
			return nil, fmt.Errorf("%s: the name says it holds keys or passwords, so it is not committed", c.Path)
		}
		mode, now, err := r.blobAt(ctx, repoDir, head, c.Path)
		if err != nil {
			return nil, err
		}
		d := FileDifference{Path: c.Path, New: now == "", Delete: c.Delete, Conflict: now != c.Base}
		if now != "" {
			if d.Before, err = git("cat-file", "blob", now); err != nil {
				return nil, err
			}
		}
		wanted := ""
		if !c.Delete {
			// Through the repository's own rules for line ends, as git add does,
			// and shown as it is then committed.
			text := filepath.Join(dir, "text")
			if err := os.WriteFile(text, []byte(c.Text), 0o600); err != nil {
				return nil, err
			}
			if wanted, err = git("hash-object", "-w", "--path="+c.Path, "--", text); err != nil {
				return nil, err
			}
			wanted = strings.TrimSpace(wanted)
			if d.After, err = git("cat-file", "blob", wanted); err != nil {
				return nil, err
			}
		}
		if wanted == now {
			continue
		}
		if c.Delete {
			_, err = git("update-index", "--force-remove", "--", c.Path)
		} else {
			if mode == "" {
				mode = "100644"
			}
			_, err = git("update-index", "--add", "--cacheinfo", mode+","+wanted+","+c.Path)
		}
		if err != nil {
			return nil, err
		}
		review.Files = append(review.Files, d)
		fmt.Fprintf(named, "%q %q %q %v\n", c.Path, now, wanted, d.Conflict)
	}
	tree, err := git("write-tree")
	if err != nil {
		return nil, err
	}
	review.tree, review.Token = strings.TrimSpace(tree), hex.EncodeToString(named.Sum(nil))
	return review, nil
}

// PushFiles pushes to branch at remote one commit on the checkout's HEAD, of
// exactly what ReviewFiles showed as token. The checkout does not change: a
// fetch brings it the commit. before is told the commit before it is sent, and
// stops it with an error. The caller holds the checkout as for ReviewFiles.
func (r *Runner) PushFiles(ctx context.Context, repoDir, remote, branch string, changes []FileChange, token, message string, before func(commit string) error) error {
	// Held although nothing is written: a push that outlives Brine then keeps the
	// next fetch waiting, which would otherwise ask the remote too early.
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return err
	}
	defer release()
	ctx, dir, done, err := aside(ctx, repoDir)
	if err != nil {
		return err
	}
	defer done()
	review, err := r.reviewFiles(ctx, repoDir, dir, changes)
	switch {
	case err != nil:
		return err
	case review.Conflict():
		return ErrConflict
	case review.Token != token:
		return ErrReviewStale
	case len(review.Files) == 0:
		return ErrNothingToCommit
	}
	commit, err := r.commitTree(ctx, repoDir, review.tree, review.head, message)
	if err != nil {
		return err
	}
	address, err := r.output(ctx, repoDir, "--git-dir=.git", "remote", "get-url", "--push", "origin")
	if err != nil {
		return err
	}
	ctx, forget, err := r.authorize(ctx, strings.TrimSpace(address))
	if err != nil {
		return err
	}
	defer forget()
	if err := before(commit); err != nil {
		return err
	}
	// By its address: a push to "origin" would note in the checkout a commit that
	// the checkout does not have.
	return r.send(ctx, repoDir, remote, commit, branch, io.Discard)
}
