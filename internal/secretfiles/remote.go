package secretfiles

import (
	"context"
	"errors"

	"github.com/umayr/brine/internal/agentclient"
)

type remote struct {
	client *agentclient.Client
	epoch  string
}

// NewRemote writes through a deployment session, only if the target advertises
// the contract.
func NewRemote(ctx context.Context, c *agentclient.Client, epoch string) (Writer, error) {
	supported, err := c.SecretFilesSupported(ctx, epoch, Contract)
	if err != nil {
		return nil, &Error{Reason: "target capabilities unavailable"}
	}
	if !supported {
		return nil, &Error{Reason: ReasonUnsupported}
	}
	return remote{c, epoch}, nil
}

// RemoteRequirements asks the target about a snapshot it has staged.
func RemoteRequirements(ctx context.Context, c *agentclient.Client, epoch, stack, stageID, manifestSHA256 string) ([]Requirement, error) {
	entries, err := c.SecretRequirements(ctx, epoch, Contract, stack, stageID, manifestSHA256)
	if err != nil {
		return nil, remoteError(err)
	}
	required := make([]Requirement, len(entries))
	for i, e := range entries {
		required[i] = Requirement{Name: e.Name, UID: e.UID, GID: e.GID, Mode: e.Mode}
	}
	return required, nil
}

func (r remote) Write(ctx context.Context, stack string, req Requirement, value []byte) error {
	return remoteError(r.client.WriteSecretFile(ctx, r.epoch, stack, req.Name, req.UID, req.GID, req.Mode, value))
}

func (r remote) Remove(ctx context.Context, stack, name string) error {
	return remoteError(r.client.RemoveSecretFile(ctx, r.epoch, stack, name))
}

func remoteError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agentclient.ErrSecretFileExternal):
		return ErrExternal
	case errors.Is(err, agentclient.ErrSecretFileInvalid):
		return ErrInvalid
	}
	return ErrUnavailable
}
