package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// Runner shells out to the system git binary.
type Runner struct {
	Binary      string              // path to git, default "git"
	ObservePull PullObserverFactory // optional startup-only event journal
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
	// "--" terminates option parsing so a crafted URL cannot be interpreted
	// as a git clone flag (e.g. --upload-pack).
	args := []string{"clone", "--branch", branch, "--depth", "1", "--", url, destDir}
	if err := r.runClone(ctx, args...); err != nil {
		return err
	}
	r.keepFoldersPrivate(ctx, destDir)
	return nil
}

// keepFoldersPrivate takes group and other write off the checkout's folders,
// those that hold tracked files and the checkout itself, which Git makes with
// the process's umask. Dill refuses to resolve a stack's relative bind mounts
// in a folder that others can write. It is done after a clone and on every
// pull, so a checkout made before is put right then; it never fails either,
// and a folder it cannot change is left for Dill to refuse with its reason.
// Folders Git does not track, such as a bind mount's data, are not touched.
func (r *Runner) keepFoldersPrivate(ctx context.Context, repoDir string) {
	files, err := r.TrackedFiles(ctx, repoDir, "")
	if err != nil {
		return
	}
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return
	}
	defer root.Close()
	dirs := map[string]bool{".": true}
	for _, f := range files {
		for d := path.Dir(f); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for d := range dirs {
		info, err := root.Lstat(d)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 == 0 {
			continue // gone, a link or already private
		}
		_ = root.Chmod(d, info.Mode().Perm()&^0o022)
	}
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
	r.keepFoldersPrivate(ctx, repoDir)
	defer r.keepFoldersPrivate(ctx, repoDir) // and the folders the pull added
	dirty, err := r.HasChanges(ctx, repoDir)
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
	args := append([]string{"pull", "--ff-only", "--quiet"}, source...)
	if err := r.run(ctx, repoDir, args...); err != nil {
		return false, err
	}
	after, err := r.HeadRef(ctx, repoDir)
	if err != nil {
		return false, fmt.Errorf("head ref after pull: %w", err)
	}
	return before != after, nil
}

// Push commits explicitly staged changes and pushes to origin.
// Output is written to w.
func (r *Runner) Push(ctx context.Context, repoDir, message string, w io.Writer) error {
	if err := r.runWriter(ctx, repoDir, w, "commit", "-m", message); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	if err := r.runWriter(ctx, repoDir, w, "push"); err != nil {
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
	spec := "."
	if folder != "" {
		spec = folder
	}
	// Do not let Git discover an enclosing repository if workspace metadata is missing.
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "ls-files", "-z", "--stage", "--", spec)
	if err != nil {
		return nil, err
	}
	prefix := strings.Trim(filepath.ToSlash(folder), "/")
	if prefix != "" {
		prefix += "/"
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
	cmd.Stdout = output
	cmd.Stderr = io.MultiWriter(output, &errBuf)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("git %s: %s", args[0], msg)
	}
	return nil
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
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return out.String(), nil
}

// command suppresses client hooks discovered through core.hooksPath, including
// template-installed hooks. Other configuration, including core.fsmonitor,
// helpers and filters are still trusted and may execute.
func (r *Runner) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.Binary, append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	if repo, _ := ctx.Value(reviewedSourceContextKey{}).(string); repo != "" {
		cmd = exec.CommandContext(ctx, r.Binary, append([]string{"--git-dir=" + filepath.Join(repo, ".git"), "--work-tree=" + repo, "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Env = captureEnvironment(os.Environ())
	}
	return cmd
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
