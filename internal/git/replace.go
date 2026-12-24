package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrDiverged means a pull cannot fast-forward: the remote does not hold the
	// checkout's commit.
	ErrDiverged = errors.New("the remote's history no longer holds this checkout's commit: it was rewritten, or the checkout has commits that were never pushed")
	// ErrReviewStale means what the owner confirmed is not what is there now.
	ErrReviewStale = errors.New("the checkout or the remote changed since the review; review again. Nothing was changed")
)

// ErrBranchChanged means Git settings name another branch than the checkout's.
var ErrBranchChanged = errors.New("the checkout is not on the branch set in Git settings")

// CheckBranch refuses when the checkout follows another branch than branch,
// which a pull would keep following. A checkout of a tag is on no branch, and
// what cannot be read here is left for the pull to report.
func (r *Runner) CheckBranch(ctx context.Context, repoDir, branch string) error {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--abbrev-ref", "HEAD")
	current := strings.TrimSpace(out)
	if err != nil || branch == "" || current == "" || current == "HEAD" || current == branch {
		return nil
	}
	return ErrBranchChanged
}

// replacedRefs is where the commits a checkout held before it took the remote's
// version are kept.
const replacedRefs = "refs/brine/replaced/"

// maxReviewLines bounds each list of a review.
const maxReviewLines = 50

// Replacement is what taking the remote's version of a branch would do.
type Replacement struct {
	Branch, ShortTo string
	// Commits and Changes are what the checkout would no longer hold: commits
	// the remote lacks, and uncommitted changes to tracked files.
	Commits, Changes []string
	// More counts the commits left out of Commits.
	More int
	// Token names everything reviewed.
	Token    string
	from, to string
	keep     string // the commit that holds what is given up
}

// ReviewRemote fetches branch and reports what UseRemote would do. It changes
// nothing in the working tree.
func (r *Runner) ReviewRemote(ctx context.Context, repoDir, branch string) (*Replacement, error) {
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := r.run(ctx, repoDir, "--git-dir=.git", "check-ref-format", "refs/heads/"+branch); err != nil {
		return nil, fmt.Errorf("the branch name %q is not valid", branch)
	}
	remote, err := r.output(ctx, repoDir, "--git-dir=.git", "ls-remote", "--get-url", "origin")
	if err != nil {
		return nil, err
	}
	fetchCtx, done, err := r.authorize(ctx, strings.TrimSpace(remote))
	if err != nil {
		return nil, err
	}
	defer done()
	if err := r.run(fetchCtx, repoDir, "--git-dir=.git", "fetch", "--quiet", "origin", "+refs/heads/"+branch+":refs/remotes/origin/"+branch); err != nil {
		return nil, err
	}
	return r.replacement(ctx, repoDir, branch)
}

// UseRemote makes the checkout hold what ReviewRemote fetched, when nothing has
// changed since that review. What it held, commits and uncommitted changes, is
// kept under refs/brine/replaced first. Untracked and ignored files are never
// touched. before, when not nil, runs once the review still holds and before
// anything changes. It returns the new short revision.
func (r *Runner) UseRemote(ctx context.Context, repoDir, branch, token string, before func() error) (string, error) {
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return "", err
	}
	defer release()
	now, err := r.replacement(ctx, repoDir, branch)
	if err != nil {
		return "", err
	}
	if now.Token != token {
		return "", ErrReviewStale
	}
	remote, err := r.output(ctx, repoDir, "--git-dir=.git", "ls-remote", "--get-url", "origin")
	if err != nil {
		return "", err
	}
	modules, err := r.modulesAt(ctx, repoDir, now.to, strings.TrimSpace(remote))
	if err != nil {
		return "", err
	}
	if before != nil {
		if err := before(); err != nil {
			return "", err
		}
	}
	name := replacedRefs + time.Now().UTC().Format("20060102T150405.000000000")
	if err := r.run(ctx, repoDir, "--git-dir=.git", "update-ref", name, now.keep); err != nil {
		return "", err
	}
	if _, err := r.withModules(ctx, repoDir, modulesDir(repoDir), modules, func() error {
		for _, args := range [][]string{
			{"checkout", "--quiet", "--force", "-B", branch, now.to},
			{"config", "branch." + branch + ".remote", "origin"},
			{"config", "branch." + branch + ".merge", "refs/heads/" + branch},
			{"remote", "set-branches", "origin", branch},
		} {
			if err := r.run(ctx, repoDir, append([]string{"--git-dir=.git", "--work-tree=."}, args...)...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return "", err
	}
	return now.ShortTo, nil
}

func (r *Runner) replacement(ctx context.Context, repoDir, branch string) (*Replacement, error) {
	var failed error
	read := func(args ...string) string {
		if failed != nil {
			return ""
		}
		out, err := r.output(ctx, repoDir, append([]string{"--git-dir=.git", "--work-tree=."}, args...)...)
		failed = err
		return strings.TrimRight(out, "\n")
	}
	rep := &Replacement{Branch: branch}
	rep.from = read("rev-parse", "--verify", "HEAD")
	rep.to = read("rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}")
	rep.ShortTo = read("rev-parse", "--short", rep.to)
	lost := rep.to + ".." + rep.from
	if commits := read("log", "--no-decorate", "--no-show-signature", "--format=%h %s", "--max-count="+strconv.Itoa(maxReviewLines), lost); commits != "" {
		rep.Commits = strings.Split(commits, "\n")
	}
	count, _ := strconv.Atoi(read("rev-list", "--count", lost))
	rep.More = count - len(rep.Commits)
	rep.keep = rep.from
	var tree string
	if status := read("status", "--porcelain", "--untracked-files=no"); status != "" {
		rep.Changes = strings.Split(status, "\n")
		if len(rep.Changes) > maxReviewLines {
			rep.Changes = append(rep.Changes[:maxReviewLines], fmt.Sprintf("and %d more", len(rep.Changes)-maxReviewLines))
		}
		// A commit of the changes, made without touching anything.
		rep.keep = read("-c", "user.name=Brine", "-c", "user.email=brine@localhost", "stash", "create")
		tree = read("rev-parse", "--verify", rep.keep+"^{tree}")
	}
	current := read("rev-parse", "--abbrev-ref", "HEAD")
	incoming := read("ls-tree", "-r", "-z", "--name-only", rep.to)
	if failed != nil {
		return nil, failed
	}
	if err := r.refuseOverwrites(ctx, repoDir, split(incoming)); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{branch, current, rep.from, rep.to, tree}, "\x00")))
	rep.Token = hex.EncodeToString(sum[:])
	return rep, nil
}

// split reads a list Git ended each entry of with a zero byte.
func split(list string) []string {
	if list == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(list, "\x00"), "\x00")
}

// refuseOverwrites refuses when writing one of names would replace something
// Git does not track: an untracked or ignored file, such as data a container
// wrote to a relative bind mount, or a link where a folder would be. Git refuses
// to overwrite an untracked file but replaces an ignored one.
func (r *Runner) refuseOverwrites(ctx context.Context, repoDir string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	list, err := r.tracked(ctx, repoDir, "")
	if err != nil {
		return fmt.Errorf("list tracked files: %w", err)
	}
	tracked, submodule := map[string]bool{}, map[string]bool{}
	for _, f := range list {
		tracked[f.path], submodule[f.path] = true, f.mode == "160000"
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range names {
		parts := strings.Split(name, "/")
		for i := range parts {
			prefix := strings.Join(parts[:i+1], "/")
			info, err := root.Lstat(prefix)
			if err == nil && submodule[prefix] && info.IsDir() && i < len(parts)-1 {
				continue // what is in it is not Git's
			}
			if errors.Is(err, fs.ErrNotExist) || (err == nil && tracked[prefix]) {
				break // nothing there, or Git's own to replace
			}
			if err != nil {
				return fmt.Errorf("blocked: cannot check %s, which would be added: %w", name, err)
			}
			if last := i == len(parts)-1; last && info.IsDir() && allTracked(root, prefix, tracked) {
				break // a folder of Git's becomes a file or a submodule
			} else if last || !info.IsDir() {
				return fmt.Errorf("blocked: it would overwrite %s, which Git does not track; move it, or remove it from the repository", prefix)
			}
		}
	}
	return nil
}

// allTracked reports whether folder holds nothing but tracked files.
func allTracked(root *os.Root, folder string, tracked map[string]bool) bool {
	return fs.WalkDir(root.FS(), folder, func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !tracked[name] {
			err = fs.ErrExist
		}
		return err
	}) == nil
}
