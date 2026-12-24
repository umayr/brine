package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/store"
)

const defaultCreateTimeout = 5 * time.Minute

// ErrClone means git could not clone the repository: a wrong URL or branch, no
// access, or a repository git refuses to read. Git's own output is not kept,
// because it can contain credentials from the URL.
var ErrClone = errors.New("Git clone failed")

// ErrNoEntrypoint means the cloned folder does not hold the recipe file.
var ErrNoEntrypoint = errors.New("entrypoint: the repository's folder holds no such file; check git.folder and entrypoint")

// CreateFailure is the message for a Git stack that could not be created.
func CreateFailure(err error) string {
	if errors.Is(err, gitcred.ErrPasswordInURL) {
		return gitcred.ErrPasswordInURL.Error()
	}
	if errors.Is(err, ErrSignIn) {
		return "Git could not clone the repository: " + ErrSignIn.Error()
	}
	if errors.Is(err, ErrNoBranch) {
		return "Git could not clone the repository: it has no branch of that name. Check the branch; an empty repository needs a first commit."
	}
	if errors.Is(err, ErrNoEntrypoint) {
		return ErrNoEntrypoint.Error()
	}
	if module := (*SubmoduleError)(nil); errors.As(err, &module) {
		return "The stack was not created: " + module.Error()
	}
	if errors.Is(err, ErrClone) {
		return "Git could not clone the repository; check the URL, the branch and the credential in Settings → Git, then retry"
	}
	return "Git stack creation failed; check the stack name before retrying"
}

type attemptStore interface {
	CreateGitAttempt(context.Context, string, *store.GitSource, string, func(context.Context, string) error) (*store.Stack, error)
}

// CreateContext bounds the entire Git creation attempt, including lock wait.
func CreateContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = defaultCreateTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// CreateStack uses the caller's bounded creation context.
func CreateStack(ctx context.Context, st store.StackStore, runner *Runner, name string, src *store.GitSource, entrypoint string) (*store.Stack, error) {
	attempts, ok := st.(attemptStore)
	if !ok || runner == nil {
		return nil, errors.New("Git stack creation unavailable")
	}
	if err := gitcred.CheckURL(src.URL); err != nil {
		return nil, err
	}
	return attempts.CreateGitAttempt(ctx, name, src, entrypoint, func(ctx context.Context, dest string) error {
		if err := runner.Clone(SourceContext(ctx, src), src.URL, src.Branch, dest); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if module := (*SubmoduleError)(nil); errors.As(err, &module) {
				return module
			}
			for _, known := range []error{ErrSignIn, ErrNoBranch} {
				if errors.Is(err, known) {
					return errors.Join(ErrClone, known)
				}
			}
			return ErrClone
		}
		file := entrypoint
		if file == "" {
			file = "compose.pkl"
		}
		if info, err := os.Stat(filepath.Join(dest, filepath.FromSlash(src.Folder), file)); err != nil || info.IsDir() {
			return ErrNoEntrypoint
		}
		return nil
	})
}
