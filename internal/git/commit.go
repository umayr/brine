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
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrPushUnknown means the push was sent and its end was not heard.
	ErrPushUnknown = errors.New("whether the push reached the remote is unknown")
	// ErrNothingToCommit means the checkout holds nothing Brine would commit.
	ErrNothingToCommit = errors.New("there is nothing to commit")
)

// Change is a file Commit and push would commit.
type Change struct {
	Status string `json:"status"` // changed, deleted or new
	Path   string `json:"path"`
}

// Commit is what CommitAndPush would do, as reviewed.
type Commit struct {
	Branch string   `json:"branch"`
	Files  []Change `json:"files"`
	// Commits are those the remote lacks, which are pushed too. More counts the
	// ones left out of Commits.
	Commits []string `json:"commits,omitempty"`
	More    int      `json:"more,omitempty"`
	// Arrived says that the commits Brine took for unpushed are on the remote.
	Arrived bool `json:"arrived,omitempty"`
	// Secrets are the files that look like secrets. While there are any,
	// nothing is committed or pushed.
	Secrets []string `json:"secrets,omitempty"`
	// Token names everything reviewed.
	Token      string `json:"token"`
	head, tree string
	ahead      []string
}

// secretName matches the names that files holding keys and passwords commonly
// have. Contents are not read.
var secretName = regexp.MustCompile(`(?i)^(\.env(\..+)?|.+\.env|.+\.(pem|key|p12|pfx|jks|keystore)|id_(rsa|dsa|ecdsa|ed25519)|\.htpasswd|\.netrc)$`)

func looksSecret(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".example", ".sample", ".template":
		return false
	}
	return secretName.MatchString(path.Base(name))
}

// Outgoing reports what the checkout holds that the remote is not known to:
// the files CommitAndPush would commit, and the number of commits that were
// never pushed. editor names the files Brine's editor made, from the top of the
// checkout; no other untracked file is ever listed.
func (r *Runner) Outgoing(ctx context.Context, repoDir, branch string, editor []string) ([]Change, int, error) {
	files, err := r.changes(ctx, repoDir, editor)
	if err != nil {
		return nil, 0, err
	}
	commits, err := r.unpushed(ctx, repoDir, branch)
	return files, len(commits), err
}

// unpushed lists the commits of HEAD that the last fetch of branch did not see.
func (r *Runner) unpushed(ctx context.Context, repoDir, branch string) ([]string, error) {
	// A checkout of a tag follows no branch.
	if _, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err != nil {
		return nil, nil
	}
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-list", "refs/remotes/origin/"+branch+"..HEAD")
	return strings.Fields(out), err
}

func (r *Runner) changes(ctx context.Context, repoDir string, editor []string) ([]Change, error) {
	at := []string{"--git-dir=.git", "--work-tree=.", "--literal-pathspecs"}
	unmerged, err := r.output(ctx, repoDir, append(at, "ls-files", "-z", "--unmerged")...)
	if err != nil {
		return nil, err
	}
	if unmerged != "" {
		return nil, errors.New("the checkout has an unfinished merge; finish it with Git")
	}
	out, err := r.output(ctx, repoDir, append(at, "diff", "--no-renames", "--no-ext-diff", "--name-status", "-z", "HEAD", "--")...)
	if err != nil {
		return nil, err
	}
	var files []Change
	// Status and path take turns.
	for fields := split(out); len(fields) >= 2; fields = fields[2:] {
		status := "changed"
		switch fields[0] {
		case "A":
			status = "new"
		case "D":
			status = "deleted"
		}
		files = append(files, Change{status, fields[1]})
	}
	if len(editor) > 0 {
		out, err := r.output(ctx, repoDir, append(append(at, "ls-files", "-z", "--others", "--exclude-standard", "--"), editor...)...)
		if err != nil {
			return nil, err
		}
		for _, name := range split(out) {
			files = append(files, Change{"new", name})
		}
	}
	slices.SortFunc(files, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

// ReviewCommit reports what CommitAndPush would commit and push to branch,
// after fetching it. It changes neither the files nor the index.
func (r *Runner) ReviewCommit(ctx context.Context, repoDir, branch string, editor []string) (*Commit, error) {
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	defer release()
	return r.reviewCommit(ctx, repoDir, branch, editor)
}

func (r *Runner) reviewCommit(ctx context.Context, repoDir, branch string, editor []string) (*Commit, error) {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, err
	}
	current := strings.TrimSpace(out)
	if current == "HEAD" {
		return nil, errors.New("the checkout is not on a branch, so there is nowhere to push to")
	}
	if branch != "" && branch != current {
		return nil, ErrBranchChanged
	}
	review := &Commit{Branch: current}
	if review.Files, err = r.changes(ctx, repoDir, editor); err != nil {
		return nil, err
	}
	out, err = r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, err
	}
	review.head = strings.TrimSpace(out)
	var paths []string
	for _, f := range review.Files {
		paths = append(paths, f.Path)
		if f.Status != "deleted" && looksSecret(f.Path) {
			review.Secrets = append(review.Secrets, f.Path)
		}
	}
	if err := r.compare(ctx, repoDir, review); err != nil {
		return nil, err
	}
	if review.tree, err = r.treeWith(ctx, repoDir, review.head, paths); err != nil {
		return nil, err
	}
	named := append([]string{current, review.head, review.tree}, paths...)
	sum := sha256.Sum256([]byte(strings.Join(append(named, review.ahead...), "\x00")))
	review.Token = hex.EncodeToString(sum[:])
	return review, nil
}

// compare fetches the branch, when there is something to push, and fills in the
// commits the remote lacks: a push that did arrive, or commits the remote has
// since dropped, show here before anything is sent.
func (r *Runner) compare(ctx context.Context, repoDir string, review *Commit) error {
	before, err := r.unpushed(ctx, repoDir, review.Branch)
	if err != nil || len(before) == 0 && len(review.Files) == 0 {
		return err
	}
	remote, err := r.output(ctx, repoDir, "--git-dir=.git", "ls-remote", "--get-url", "origin")
	if err != nil {
		return err
	}
	fetchCtx, done, err := r.authorize(ctx, strings.TrimSpace(remote))
	if err != nil {
		return err
	}
	defer done()
	ref := "refs/remotes/origin/" + review.Branch
	if err := r.run(fetchCtx, repoDir, "--git-dir=.git", "fetch", "--quiet", "origin", "+refs/heads/"+review.Branch+":"+ref); err != nil {
		return fmt.Errorf("the remote could not be compared, so nothing was committed or pushed: %w", err)
	}
	if review.ahead, err = r.unpushed(ctx, repoDir, review.Branch); err != nil || len(review.ahead) == 0 {
		review.Arrived = err == nil && len(before) > 0
		return err
	}
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "log", "--no-decorate", "--no-show-signature", "--format=%h %s", "--max-count="+strconv.Itoa(maxReviewLines), ref+"..HEAD")
	if err != nil {
		return err
	}
	review.Commits = strings.Split(strings.TrimRight(out, "\n"), "\n")
	review.More = len(review.ahead) - len(review.Commits)
	// Every file any of them holds is published, a later removal or not.
	out, err = r.output(ctx, repoDir, "--git-dir=.git", "-c", "core.quotePath=false", "log", "-m", "--no-decorate", "--no-show-signature", "--no-renames", "--diff-filter=d", "--name-only", "--format=", ref+"..HEAD")
	if err != nil {
		return err
	}
	for _, name := range strings.Split(out, "\n") {
		if name != "" && looksSecret(name) && !slices.Contains(review.Secrets, name) {
			review.Secrets = append(review.Secrets, name)
		}
	}
	return nil
}

// treeWith writes the tree of head with paths as they are now in the checkout,
// through an index of its own: the checkout's index is left as it is.
func (r *Runner) treeWith(ctx context.Context, repoDir, head string, paths []string) (string, error) {
	dir, err := os.MkdirTemp("", "brine-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	var out bytes.Buffer
	for _, args := range [][]string{
		{"read-tree", head},
		append([]string{"update-index", "--add", "--remove", "--"}, paths...),
		{"write-tree"},
	} {
		out.Reset()
		var failed bytes.Buffer
		cmd := r.command(ctx, append([]string{"--git-dir=.git", "--work-tree=."}, args...)...)
		cmd.Dir = repoDir
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+filepath.Join(dir, "index"))
		cmd.Stdout, cmd.Stderr = &out, &failed
		if err := runCmd(ctx, cmd); err != nil {
			return "", commandFailure(args[0], strings.TrimSpace(failed.String()+" "+err.Error()))
		}
	}
	return strings.TrimSpace(out.String()), nil
}

// CommitAndPush commits exactly what ReviewCommit showed and pushes it to the
// reviewed branch. The commit is pushed before the checkout takes it, so a push
// the remote refuses leaves the checkout as it was. Where the push's outcome is
// unknown the checkout keeps the commit, and the error is ErrPushUnknown.
// Output is written to w.
func (r *Runner) CommitAndPush(ctx context.Context, repoDir, branch, token, message string, editor []string, w io.Writer) error {
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return err
	}
	defer release()
	review, err := r.reviewCommit(ctx, repoDir, branch, editor)
	if err != nil {
		return err
	}
	if review.Token != token {
		return ErrReviewStale
	}
	if review.Arrived && len(review.Files) == 0 {
		return nil
	}
	if len(review.Files) == 0 && len(review.ahead) == 0 {
		return ErrNothingToCommit
	}
	if len(review.Secrets) > 0 {
		return fmt.Errorf("refused %s: the name says it holds keys or passwords. Nothing was committed or pushed", strings.Join(review.Secrets, ", "))
	}
	remote, err := r.output(ctx, repoDir, "--git-dir=.git", "remote", "get-url", "--push", "origin")
	if err != nil {
		return err
	}
	pushCtx, done, err := r.authorize(ctx, strings.TrimSpace(remote))
	if err != nil {
		return err
	}
	defer done()
	// Without file changes there is nothing to commit, only commits to push.
	commit := review.head
	if len(review.Files) > 0 {
		identity := []string{"--git-dir=.git"}
		if _, err := r.output(ctx, repoDir, "--git-dir=.git", "var", "GIT_COMMITTER_IDENT"); err != nil {
			identity = append(identity, "-c", "user.name=Brine", "-c", "user.email=brine@localhost")
		}
		out, err := r.output(ctx, repoDir, append(identity, "commit-tree", review.tree, "-p", review.head, "-m", message)...)
		if err != nil {
			return err
		}
		commit = strings.TrimSpace(out)
	}

	var report bytes.Buffer
	out2 := &lockedWriter{w: io.MultiWriter(w, &report)}
	pushErr := r.runWriter(pushCtx, repoDir, out2, "push", "--porcelain", "origin", commit+":refs/heads/"+review.Branch)
	if pushErr != nil {
		// A line starting with ! is the remote's own refusal.
		if refused := refusal(report.String()); refused != "" {
			if strings.Contains(refused, "fetch first") || strings.Contains(refused, "non-fast-forward") {
				if len(review.ahead) > 0 {
					return errors.New("the remote has commits this checkout lacks. Nothing was pushed, and the files are as before. Use Pull latest, which offers the remote's version")
				}
				return errors.New("the remote has commits this checkout lacks. Nothing was committed or pushed, and the files are as before. Pull first")
			}
			return fmt.Errorf("the remote refused the push: %s. Nothing new was committed, and the files are as before", refused)
		}
		if errors.Is(pushErr, ErrSignIn) {
			return fmt.Errorf("nothing was committed or pushed: %w", pushErr)
		}
	}

	// Pushed, or perhaps pushed: the checkout takes the commit, even when the
	// request has run out of time.
	if len(review.Files) == 0 {
		if pushErr != nil {
			return fmt.Errorf("%w: %w", ErrPushUnknown, pushErr)
		}
		return nil
	}
	paths := make([]string, len(review.Files))
	for i, f := range review.Files {
		paths[i] = f.Path
	}
	kept := context.WithoutCancel(ctx)
	err = r.run(kept, repoDir, "--git-dir=.git", "update-ref", "refs/heads/"+review.Branch, commit, review.head)
	if err == nil {
		err = r.run(kept, repoDir, append([]string{"--git-dir=.git", "--work-tree=.", "--literal-pathspecs", "reset", "--quiet", "HEAD", "--"}, paths...)...)
	}
	switch {
	case pushErr != nil:
		return fmt.Errorf("%w: %w", ErrPushUnknown, pushErr)
	case err != nil:
		return fmt.Errorf("the commit was pushed, but the checkout could not be updated: %w", err)
	}
	return nil
}

// refusal is why `git push --porcelain` says the remote did not take a ref.
func refusal(report string) string {
	for line := range strings.Lines(report) {
		if fields := strings.Split(strings.TrimSpace(line), "\t"); fields[0] == "!" {
			return fields[len(fields)-1]
		}
	}
	return ""
}
