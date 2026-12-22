package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/store"
)

// Runner shells out to the system git binary.
type Runner struct {
	Binary      string              // path to git, default "git"
	ObservePull PullObserverFactory // optional startup-only event journal
	Credentials *gitcred.Store      // what clone, fetch and push sign in with
}

// New returns a Runner using the system git binary.
func New() *Runner {
	return &Runner{Binary: "git"}
}

// Clone performs a shallow clone of url at branch into destDir.
func (r *Runner) Clone(ctx context.Context, url, branch, destDir string) error {
	if strings.HasPrefix(url, "-") {
		return fmt.Errorf("invalid git URL: must not start with '-'")
	}
	if branch == "" {
		branch = "main"
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid git branch %q", branch)
	}
	if err := gitcred.CheckURL(url); err != nil {
		return err
	}
	ctx, done, err := r.authorize(ctx, url)
	if err != nil {
		return err
	}
	defer done()
	// "--" terminates option parsing so a crafted URL cannot be interpreted
	// as a git clone flag (e.g. --upload-pack).
	args := []string{"clone", "--branch", branch, "--depth", "1", "--", url, destDir}
	return r.runClone(ctx, args...)
}

// Pull fetches from origin and fast-forwards the current branch.
// Returns true if the local HEAD changed (i.e. there were upstream commits).
func (r *Runner) Pull(ctx context.Context, repoDir string) (bool, error) {
	return r.pull(ctx, repoDir, nil)
}

type reviewedSourceContextKey struct{}

// PullBranch uses the explicitly reviewed repository/branch, never mutable
// origin/upstream configuration. It still rejects dirty or wrong-branch work.
func (r *Runner) PullBranch(ctx context.Context, repoDir, remote, branch string) (bool, error) {
	var err error
	ctx, err = reviewedContext(ctx, repoDir)
	if err != nil {
		return false, err
	}
	if remote == "" || branch == "" || strings.HasPrefix(remote, "-") || strings.HasPrefix(branch, "-") {
		return false, fmt.Errorf("invalid reviewed Git source")
	}
	effective, e := r.output(ctx, repoDir, "ls-remote", "--get-url", "--", remote)
	if e != nil || strings.TrimSpace(effective) != remote {
		return false, fmt.Errorf("reviewed Git URL was rewritten")
	}
	current, e := r.output(ctx, repoDir, "symbolic-ref", "--short", "HEAD")
	if e != nil || strings.TrimSpace(current) != branch {
		return false, fmt.Errorf("reviewed Git branch changed")
	}
	return r.pull(ctx, repoDir, []string{"--", remote, branch})
}
func (r *Runner) pull(ctx context.Context, repoDir string, source []string) (changed bool, resultErr error) {
	observer, _ := ctx.Value(pullObserverContextKey{}).(PullObserver)
	if observer == nil && r.ObservePull != nil {
		var e error
		observer, e = r.ObservePull(ctx, repoDir)
		if e != nil {
			return false, e
		}
	}
	if observer != nil {
		defer func() { observer.Finished(changed, resultErr) }()
	}
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return false, fmt.Errorf("pull blocked: %w", err)
	}
	defer release()
	dirty, err := r.hasTrackedChanges(ctx, repoDir)
	if err != nil {
		return false, fmt.Errorf("check working tree: %w", err)
	}
	if dirty {
		return false, fmt.Errorf("pull blocked: uncommitted local changes; review and commit or discard them first")
	}
	before, err := r.HeadRef(ctx, repoDir)
	if err != nil {
		return false, fmt.Errorf("head ref before pull: %w", err)
	}
	if observer != nil {
		if e := observer.Started(); e != nil {
			return false, e
		}
	}
	// Fetch, check, then fast-forward, rather than `pull --ff-only`: Git
	// overwrites an ignored file with an incoming tracked file of the same name,
	// and bind-mount data is usually in an ignored folder.
	// The address Git will fetch from picks the credential: the reviewed one,
	// or the branch's remote.
	var remote string
	if len(source) > 0 {
		remote = source[1]
	} else if out, err := r.output(ctx, repoDir, "ls-remote", "--get-url"); err == nil {
		remote = strings.TrimSpace(out)
	}
	fetchCtx, done, err := r.authorize(ctx, remote)
	if err != nil {
		return false, err
	}
	defer done()
	if err := r.run(fetchCtx, repoDir, append([]string{"fetch", "--quiet"}, source...)...); err != nil {
		return false, err
	}
	// A reviewed pull fetches one named branch; otherwise the branch's upstream
	// is merged, as `git pull` would, and a branch without one is refused.
	merge := "@{upstream}"
	if len(source) > 0 {
		merge = "FETCH_HEAD"
	}
	target, err := r.output(ctx, repoDir, "rev-parse", "--verify", "--quiet", merge+"^{commit}")
	if err != nil {
		return false, fmt.Errorf("pull: nothing fetched to merge: %w", err)
	}
	target = strings.TrimSpace(target)
	if err := r.refuseOverwrites(ctx, repoDir, before, target); err != nil {
		return false, err
	}
	if err := r.run(ctx, repoDir, "merge", "--ff-only", "--quiet", target); err != nil {
		return false, err
	}
	after, err := r.HeadRef(ctx, repoDir)
	if err != nil {
		return false, fmt.Errorf("head ref after pull: %w", err)
	}
	return before != after, nil
}

// refuseOverwrites refuses a fast-forward from head to target that would add a
// path that is already on disk. Such a file is not tracked, so it is untracked
// or ignored, such as data a container wrote to a relative bind mount; Git
// refuses to overwrite an untracked file but replaces an ignored one.
func (r *Runner) refuseOverwrites(ctx context.Context, repoDir, head, target string) error {
	out, err := r.output(ctx, repoDir, "--literal-pathspecs", "diff", "--no-renames", "--no-ext-diff", "--name-only", "--diff-filter=A", "-z", head, target)
	if err != nil {
		return fmt.Errorf("pull: list incoming files: %w", err)
	}
	if out == "" {
		return nil
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return fmt.Errorf("pull: %w", err)
	}
	defer root.Close()
	for _, name := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		_, err := root.Lstat(filepath.FromSlash(name))
		if err == nil {
			return fmt.Errorf("pull blocked: it would overwrite %s, which Git does not track; move it, or remove it from the repository", name)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("pull blocked: cannot check %s, which the pull would add: %w", name, err)
		}
	}
	return nil
}

// Push commits explicitly staged changes and pushes to origin.
// Output is written to w.
func (r *Runner) Push(ctx context.Context, repoDir, message string, w io.Writer) error {
	ctx, release, err := holdCheckout(ctx, repoDir)
	if err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	defer release()
	if err := r.runWriter(ctx, repoDir, w, "commit", "-m", message); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	remote := ""
	if r.Credentials != nil {
		remote, _ = r.output(ctx, repoDir, "remote", "get-url", "--push", "origin")
	}
	pushCtx, done, err := r.authorize(ctx, strings.TrimSpace(remote))
	if err != nil {
		return fmt.Errorf("git push: %w", err)
	}
	defer done()
	if err := r.runWriter(pushCtx, repoDir, w, "push"); err != nil {
		return fmt.Errorf("git push: %w", err)
	}
	return nil
}

// HasChanges returns true if the working tree has uncommitted changes.
func (r *Runner) HasChanges(ctx context.Context, repoDir string) (bool, error) {
	out, err := r.output(ctx, repoDir, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// hasTrackedChanges reports staged or unstaged changes to tracked files.
// Untracked files, such as data a container writes to a relative bind mount in
// the stack's folder, do not block a pull: refuseOverwrites still refuses an
// incoming file that would replace one, ignored or not, so nothing is lost.
func (r *Runner) hasTrackedChanges(ctx context.Context, repoDir string) (bool, error) {
	out, err := r.output(ctx, repoDir, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// HeadRef returns the full SHA of the current HEAD commit.
func (r *Runner) HeadRef(ctx context.Context, repoDir string) (string, error) {
	out, err := r.output(ctx, repoDir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ShortRef returns the abbreviated HEAD commit of the workspace repository.
func (r *Runner) ShortRef(ctx context.Context, repoDir string) (string, error) {
	// Do not let Git discover an enclosing repository if workspace metadata is missing.
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// TrackedFiles lists the files Git tracks under folder of the checkout at
// repoDir, relative to folder with forward slashes. A submodule is not a file
// and is left out. Untracked files, among them anything a container wrote to a
// relative bind mount, are never listed.
func (r *Runner) TrackedFiles(ctx context.Context, repoDir, folder string) ([]string, error) {
	// The folder is stored as typed, so "./apps/db" and "apps//db" name
	// "apps/db", which is how Git prints the paths in it.
	spec := path.Clean(filepath.ToSlash(folder))
	prefix := spec + "/"
	if spec == "." {
		prefix = ""
	}
	// Do not let Git discover an enclosing repository if workspace metadata is missing.
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "--literal-pathspecs", "ls-files", "-z", "--stage", "--", spec)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range strings.Split(out, "\x00") {
		// "<mode> <object> <stage>\t<path>"
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || strings.HasPrefix(meta, "160000 ") {
			continue
		}
		rel, ok := strings.CutPrefix(name, prefix)
		if !ok || rel == "" {
			continue
		}
		files = append(files, rel)
	}
	return files, nil
}

// CommitMessage returns the subject line of the current HEAD commit.
func (r *Runner) CommitMessage(ctx context.Context, repoDir string) (string, error) {
	out, err := r.output(ctx, repoDir, "log", "-1", "--pretty=%s")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// run executes a git command in workDir, capturing stderr on failure.
func (r *Runner) run(ctx context.Context, workDir string, args ...string) error {
	return r.runWriter(ctx, workDir, io.Discard, args...)
}

// runWriter executes a git command, writing stdout+stderr to w.
func (r *Runner) runWriter(ctx context.Context, workDir string, w io.Writer, args ...string) error {
	cmd := r.command(ctx, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	var errBuf bytes.Buffer
	output := &lockedWriter{w: w}
	stdout, stderr := &redactingWriter{w: output}, &redactingWriter{w: output}
	cmd.Stdout = stdout
	cmd.Stderr = io.MultiWriter(stderr, &errBuf)
	err := runCmd(ctx, cmd)
	stdout.flush()
	stderr.flush()
	if err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return commandFailure(args[0], msg)
	}
	return nil
}

// commandFailure is a Git command's failure, led by what it means where that is
// known.
func commandFailure(command, words string) error {
	if kind := failureKind(words); kind != nil {
		return fmt.Errorf("%w (git %s: %s)", kind, command, store.RedactURLs(words))
	}
	return fmt.Errorf("git %s: %s", command, store.RedactURLs(words))
}

// redactingWriter passes Git's output on a line at a time with the user and
// password of every URL removed, so that none is split across two writes.
type redactingWriter struct {
	w    io.Writer
	line []byte
}

func (w *redactingWriter) Write(p []byte) (int, error) {
	w.line = append(w.line, p...)
	// Progress lines end in a carriage return.
	if end := bytes.LastIndexAny(w.line, "\r\n") + 1; end > 0 {
		_, _ = io.WriteString(w.w, store.RedactURLs(string(w.line[:end])))
		w.line = append(w.line[:0], w.line[end:]...)
	}
	return len(p), nil
}

func (w *redactingWriter) flush() {
	if len(w.line) > 0 {
		_, _ = io.WriteString(w.w, store.RedactURLs(string(w.line)))
		w.line = nil
	}
}

// output runs a git command and returns stdout as a string.
func (r *Runner) output(ctx context.Context, workDir string, args ...string) (string, error) {
	cmd := r.command(ctx, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := runCmd(ctx, cmd); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", commandFailure(args[0], msg)
	}
	return out.String(), nil
}

// command suppresses client hooks discovered through core.hooksPath, including
// template-installed hooks. Other configuration, including core.fsmonitor,
// helpers and filters are still trusted and may execute. Only https, ssh and
// local paths are transports: ext:: and the like, which run a command, are
// refused whatever the environment or configuration says.
func (r *Runner) command(ctx context.Context, args ...string) *exec.Cmd {
	auth, _ := ctx.Value(authContextKey{}).(gitAuth)
	// Git's clean-up stays in the foreground, so that nothing of a command
	// outlives it.
	args = slices.Concat([]string{"-c", "core.hooksPath=/dev/null", "-c", "gc.autoDetach=false", "-c", "maintenance.autoDetach=false"}, auth.args, args)
	env := os.Environ()
	if repo, _ := ctx.Value(reviewedSourceContextKey{}).(string); repo != "" {
		args = append([]string{"--git-dir=" + filepath.Join(repo, ".git"), "--work-tree=" + repo}, args...)
		env = captureEnvironment(env)
	}
	cmd := exec.CommandContext(ctx, r.Binary, args...)
	// Without optional locks, reading the status never leaves an index.lock.
	cmd.Env = append(append(env, "GIT_ALLOW_PROTOCOL=https:ssh:file", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"), auth.env...)
	if h, _ := ctx.Value(holdKey{}).(*hold); h != nil {
		cmd.ExtraFiles = []*os.File{h.file}
	}
	ownGroup(cmd)
	return cmd
}

// runCmd runs a Git command. A helper still holding the output open after Git
// itself succeeded does not make it a failure.
func runCmd(ctx context.Context, cmd *exec.Cmd) error {
	defer func() {
		h, _ := ctx.Value(holdKey{}).(*hold)
		if h != nil && cmd.ProcessState != nil && !cmd.ProcessState.Exited() {
			h.cut = true
		}
	}()
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return err
	}
	return nil
}

// lockedWriter serializes stdout and stderr writes to the same output stream.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(p)
}

// captureEnvironment drops Git variables that would point a command at
// another repository, and turns off prompts and replace objects.
func captureEnvironment(source []string) []string {
	env := make([]string, 0, len(source)+1)
	for _, pair := range source {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_SHALLOW_FILE", "GIT_QUARANTINE_PATH", "GIT_REPLACE_REF_BASE", "GIT_TERMINAL_PROMPT", "GIT_GRAFT_FILE", "GIT_INTERNAL_SUPER_PREFIX", "GIT_PREFIX":
			continue
		}
		env = append(env, pair)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1")
}

// Shipped reports whether filename, relative to folder of the checkout at
// repoDir, is a file the stack would deploy: one Git tracks, or one of own, the
// files the editor keeps there. A file a container wrote to a bind mount is
// neither. Where Git cannot say, it is not shipped.
func (r *Runner) Shipped(ctx context.Context, repoDir, folder string, own []string, filename string) bool {
	if slices.Contains(own, filename) {
		return true
	}
	tracked, err := r.TrackedFiles(ctx, repoDir, folder)
	return err == nil && slices.Contains(tracked, filename)
}
