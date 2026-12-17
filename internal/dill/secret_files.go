package dill

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
)

// SecretFiles runs a `dill secrets` subcommand in the private runtime home.
// It returns stdout and the exit code; diagnostics are discarded so nothing
// derived from a value on stdin can surface. variableStack selects the stack
// whose non-secret variables apply to source evaluation.
func (r *Runner) SecretFiles(ctx context.Context, stdin []byte, variableStack string, args ...string) ([]byte, int, error) {
	cmd, cleanup, err := r.command(ctx, args...)
	if err != nil {
		return nil, -1, err
	}
	defer cleanup()
	if variableStack != "" && r.Variables != nil {
		values, err := r.Variables.Effective(variableStack)
		if err != nil {
			return nil, -1, errors.New("configuration variables unavailable")
		}
		for key, value := range values {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	out := captureBuffer{limit: 1 << 20}
	diagnostics := captureBuffer{limit: 64 << 10}
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout = &out
	cmd.Stderr = &diagnostics
	err = r.runTracked(ctx, cmd)
	if out.overflow {
		return nil, -1, errCaptureLimit
	}
	code := 0
	if err != nil {
		code = -1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
	}
	return out.buf.Bytes(), code, err
}
