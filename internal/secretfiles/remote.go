package secretfiles

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/umayr/brine/internal/agentclient"
)

type remote struct {
	client *agentclient.Client
	epoch  string
}

// NewRemote writes through a deployment session, only if the target has the
// secrets grant.
func NewRemote(ctx context.Context, c *agentclient.Client, epoch string) (Writer, error) {
	supported, err := c.SecretFilesSupported(ctx, epoch)
	if err != nil {
		return nil, &Error{Reason: "target capabilities unavailable"}
	}
	if !supported {
		return nil, &Error{Reason: ReasonUnsupported}
	}
	return remote{c, epoch}, nil
}

var reasonCode = regexp.MustCompile(`^[a-z_]{1,32}$`)

// RemoteProblems names the secret files the target cannot use for the given
// grants. It is empty when every file is present, and whenever the target
// cannot say, so callers keep their generic message.
func RemoteProblems(ctx context.Context, c *agentclient.Client, epoch, stack string, required []Requirement) string {
	required, err := normalize(required)
	if err != nil || len(required) == 0 {
		return ""
	}
	if supported, err := c.SecretFilesSupported(ctx, epoch); err != nil || !supported {
		return ""
	}
	grants := make([]agentclient.SecretRequirement, len(required))
	for i, r := range required {
		grants[i] = agentclient.SecretRequirement{Name: r.Name, UID: r.UID, GID: r.GID, Mode: r.Mode}
	}
	entries, err := c.SecretFileStatus(ctx, epoch, Contract, stack, grants)
	if err != nil {
		return ""
	}
	states := make([][2]string, len(entries))
	for i, e := range entries {
		states[i] = [2]string{e.Name, e.Status}
	}
	return problems("the target", states)
}

// problems formats name and status pairs. Anything that is not a plain name and
// reason code is not shown.
func problems(where string, states [][2]string) string {
	if len(states) > maxStackSecret {
		return ""
	}
	var bad []string
	for _, state := range states {
		name, status := state[0], state[1]
		if !ValidName(name) || !reasonCode.MatchString(status) {
			return ""
		}
		if status != "present" {
			bad = append(bad, name+" ("+status+")")
		}
	}
	if len(bad) == 0 {
		return ""
	}
	return "Secret files on " + where + ": " + strings.Join(bad, ", ")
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
	return normalize(required)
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
