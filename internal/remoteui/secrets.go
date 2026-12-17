package remoteui

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/secretfiles"
)

// EnableSecrets is startup-only.
func (h *Deployment) EnableSecrets(manager *secretfiles.Manager) { h.secrets = manager }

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

// targetRequirements asks the target to evaluate the source it has staged.
func targetRequirements(c *agentclient.Client, epoch, stack, stageID, manifest string) requirementsFunc {
	return func(ctx context.Context) ([]secretfiles.Requirement, error) {
		return secretfiles.RemoteRequirements(ctx, c, epoch, stack, stageID, manifest)
	}
}

// prepareStaged writes what a staged source needs and returns its grants, to
// be recorded if it is deployed.
func (h *Deployment) prepareStaged(ctx context.Context, record string, c *agentclient.Client, epoch, stack, stageID, manifest string) ([]secretfiles.Requirement, error) {
	required, err := h.prepareSecrets(ctx, record, c, epoch, stack, targetRequirements(c, epoch, stack, stageID, manifest))
	if err != nil || required != nil {
		return required, err
	}
	return h.stagedGrants(ctx, c, epoch, stack, stageID, manifest), nil
}

// stagedGrants asks for the grants of a source Brine writes nothing for, so a
// later start or restart can still name bad files. It is best effort: nil
// records nothing and blocks nothing.
func (h *Deployment) stagedGrants(ctx context.Context, c *agentclient.Client, epoch, stack, stageID, manifest string) []secretfiles.Requirement {
	if h.secrets == nil {
		return nil
	}
	if protected, err := h.secrets.IsProtected(stack); err != nil || protected {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if supported, err := c.SecretFilesSupported(ctx, epoch); err != nil || !supported {
		return nil
	}
	required, err := secretfiles.RemoteRequirements(ctx, c, epoch, stack, stageID, manifest)
	if err != nil {
		return nil
	}
	return required
}

// secretProblems explains a failed remote operation. required holds the grants
// already known; without them a staged source is asked, when there is one.
func (h *Deployment) secretProblems(ctx context.Context, c *agentclient.Client, epoch, stack string, required []secretfiles.Requirement, stageID, manifest string) string {
	if h.secrets == nil || c == nil {
		return ""
	}
	if protected, err := h.secrets.IsProtected(stack); err != nil || protected {
		return ""
	}
	// The failure may have used up the operation's deadline.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if required == nil {
		if stageID == "" || manifest == "" {
			return ""
		}
		if supported, err := c.SecretFilesSupported(ctx, epoch); err != nil || !supported {
			return ""
		}
		var err error
		if required, err = secretfiles.RemoteRequirements(ctx, c, epoch, stack, stageID, manifest); err != nil {
			return ""
		}
	}
	return secretfiles.RemoteProblems(ctx, c, epoch, stack, required)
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
		// With nothing to write, the record only serves later diagnostics.
		if work, workErr := h.secretsWork(stack, record); workErr == nil && !work {
			return nil
		}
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

// refusePreparedSecrets rejects a prepared update of a stack with managed
// bindings: Dill's prepared updates do not support secrets.
func (h *Deployment) refusePreparedSecrets(stack string) error {
	if h.secrets == nil {
		return nil
	}
	protected, err := h.secrets.IsProtected(stack)
	if err == nil && !protected {
		var snapshot secretfiles.Snapshot
		if snapshot, err = h.secrets.Store.Load(stack); err == nil && len(snapshot.Bindings) > 0 {
			return errors.New("prepared updates do not support stacks with managed secrets; no update was submitted. Deploy the reviewed configuration instead")
		}
	}
	if err != nil {
		return errors.New("secret bindings unavailable; no update was submitted")
	}
	return nil
}
