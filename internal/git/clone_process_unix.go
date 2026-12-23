//go:build linux || darwin

package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// ownGroup gives a Git command a process group of its own, so that cancelling it
// also stops the helpers it started. A helper left talking to a slow server
// would otherwise hold the output open, and the command would never return. This
// does not sandbox helpers or change Git authority.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
}

func (r *Runner) runClone(ctx context.Context, args ...string) error {
	cmd := r.command(ctx, args...)
	// Clone diagnostics can include unbounded helper output or credentials, so
	// only their start is read, for what they mean, and none is passed on.
	var words head
	cmd.Stdout = io.Discard
	cmd.Stderr = &words
	if err := runCmd(ctx, cmd); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
			err = errors.Join(ctxErr, err)
		}
		if kind := failureKind(string(words.data)); kind != nil {
			err = errors.Join(kind, err)
		}
		return fmt.Errorf("git clone: %w", err)
	}
	return nil
}
