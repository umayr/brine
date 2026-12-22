package agentcmd

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/prepared"
)

type preparedCapture func(context.Context, string, string, operation.ManagedExpectation) (prepared.BoundUpdate, error)

type preparedCaptureOutput struct{ buf bytes.Buffer }

func (b *preparedCaptureOutput) Write(data []byte) (int, error) {
	if len(data) > prepared.MaxRecordBytes-b.buf.Len() {
		return 0, prepared.ErrEvidence
	}
	return b.buf.Write(data)
}

// cliPreparedCapture uses exactly the combined binary, pinned local tools and
// catalogued path supplied by the trusted host. No shell, ambient environment,
// caller-supplied arguments, or subprocess diagnostics cross the boundary.
func cliPreparedCapture(exe, pkl, socket, daemon, state string, envs *stackEnvs) preparedCapture {
	return func(ctx context.Context, path, stack string, owned operation.ManagedExpectation) (prepared.BoundUpdate, error) {
		if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil || !filepath.IsAbs(exe) || !filepath.IsAbs(pkl) || !filepath.IsAbs(path) || !filepath.IsAbs(state) || !validDeployStack(stack) {
			return prepared.BoundUpdate{}, prepared.ErrEvidence
		}
		identity, err := coordination.DockerIdentity(daemon)
		if err != nil {
			return prepared.BoundUpdate{}, prepared.ErrEvidence
		}
		input, err := prepared.EncodeCaptureOwnership(owned)
		if err != nil {
			return prepared.BoundUpdate{}, err
		}
		args := deploymentCLIArgs("up", path, stack, socket, daemon, state, "")
		// Preserve the checked preview's effective flags and selection digest.
		// Only actions already requiring recreation can produce evidence.
		args[0] = "_prepared-capture"
		env, err := envs.child(stack, pklEnv(pkl, path))
		if err != nil {
			return prepared.BoundUpdate{}, prepared.ErrEvidence
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir, cmd.Env, cmd.WaitDelay = filepath.Dir(path), env, 2*time.Second
		var output preparedCaptureOutput
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(input), &output, io.Discard
		if err := cmd.Run(); err != nil || ctx.Err() != nil {
			return prepared.BoundUpdate{}, prepared.ErrEvidence
		}
		bound, err := prepared.DecodeCaptureUpdate(output.buf.Bytes())
		if err != nil || bound.Stack != stack || bound.Target.EndpointDigest != operation.Digest(socket) || bound.Target.QualifiedIdentityDigest != "sha256:"+identity || !bound.MatchesOwnership(owned) {
			return prepared.BoundUpdate{}, prepared.ErrEvidence
		}
		return bound, nil
	}
}
