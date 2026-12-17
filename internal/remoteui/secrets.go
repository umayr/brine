package remoteui

import (
	"context"
	"errors"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/projectsnapshot"
	"github.com/umayr/brine/internal/secretfiles"
)

// EnableSecrets is startup-only.
func (h *Deployment) EnableSecrets(manager *secretfiles.Manager, local secretfiles.Local) {
	h.secrets, h.localSecrets = manager, local
}

type requirementsFunc = func(context.Context) ([]secretfiles.Requirement, error)

// secretsWork reports whether an operation on record must prepare secrets.
func (h *Deployment) secretsWork(stack, record string) (bool, error) {
	if h.secrets == nil {
		return false, nil
	}
	return h.secrets.HasWork(stack, secretfiles.RemoteTarget(record))
}

// prepareSecrets writes managed files to the target over its deployment session.
func (h *Deployment) prepareSecrets(ctx context.Context, record string, c *agentclient.Client, epoch, stack string, requirements requirementsFunc) ([]secretfiles.Requirement, error) {
	if h.secrets == nil {
		return nil, nil
	}
	return h.secrets.Prepare(ctx, stack, secretfiles.RemoteTarget(record),
		func(ctx context.Context) (secretfiles.Writer, error) { return secretfiles.NewRemote(ctx, c, epoch) }, requirements)
}

// capturedRequirements evaluates exactly the source being sent to the target.
func (h *Deployment) capturedRequirements(stack string, snap projectsnapshot.Snapshot) requirementsFunc {
	return func(ctx context.Context) ([]secretfiles.Requirement, error) {
		if h.localSecrets.Runner == nil {
			return nil, secretfiles.ErrUnavailable
		}
		return h.localSecrets.SnapshotRequirements(ctx, stack, snap)
	}
}

// reviewedRequirements reuses those of the source the operator reviewed.
func reviewedRequirements(required []secretfiles.Requirement) requirementsFunc {
	return func(context.Context) ([]secretfiles.Requirement, error) {
		if required == nil {
			return nil, &secretfiles.Error{Reason: secretfiles.ReasonReviewChanged}
		}
		return required, nil
	}
}

// secretsSubmitted keeps the owners and modes of a deploy about to be sent, so
// a later start or restart of it can rewrite the same files.
func (h *Deployment) secretsSubmitted(stack, record, request string, required []secretfiles.Requirement) error {
	if h.secrets == nil || required == nil {
		return nil
	}
	if err := h.secrets.Store.Submitted(stack, secretfiles.RemoteTarget(record), request, required); err != nil {
		return errors.New("secret records unavailable; no operation was started")
	}
	return nil
}

// secretsSucceeded is best effort: without the record, a later start or restart
// is refused until the next deploy.
func (h *Deployment) secretsSucceeded(stack, record, request string) {
	if h.secrets != nil {
		_ = h.secrets.Store.Succeeded(stack, secretfiles.RemoteTarget(record), request)
	}
}
