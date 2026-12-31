package deploys

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// The secret files a stack needs on its host, which a person may have to give
// before it can be planned.

const secretStatusTimeout = 5 * time.Second

// evaluated is the stack as its host evaluates it to say which files it needs.
func (s *Service) evaluated(ctx context.Context, stack *store.Stack) (hostdeploy.PlanInput, error) {
	in := hostdeploy.PlanInput{Stack: stack.ID, Entrypoint: stack.EffectiveEntrypoint()}
	host, deploys := s.Host(stack)
	if !deploys {
		return in, hostdeploy.ErrNotDeployable
	}
	in.Host = host
	var err error
	if in.Variables, err = s.Variables(stack.ID); err != nil {
		return in, err
	}
	in.Source, err = s.Source(ctx, stack, nil)
	return in, err
}

// DeclaredSecrets are the secret files the stack's source needs, as its host
// says, with no status: see SecretStatus.
func (s *Service) DeclaredSecrets(ctx context.Context, stack *store.Stack) ([]secretfiles.Status, error) {
	in, err := s.evaluated(ctx, stack)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, secretStatusTimeout)
	defer cancel()
	required, err := s.Requests.Requirements(ctx, in)
	if err != nil {
		return nil, err
	}
	out := make([]secretfiles.Status, len(required))
	for i, r := range required {
		out[i].Requirement = r
	}
	return out, nil
}

// SecretStatus fills in the status the stack's host reports for each file. One
// it does not answer for keeps none, which is unknown.
func (s *Service) SecretStatus(ctx context.Context, stack *store.Stack, declared []secretfiles.Status) {
	host, deploys := s.Host(stack)
	if !deploys || len(declared) == 0 {
		return
	}
	required := make([]secretfiles.Requirement, len(declared))
	for i, d := range declared {
		required[i] = d.Requirement
	}
	ctx, cancel := context.WithTimeout(ctx, secretStatusTimeout)
	defer cancel()
	states, err := s.Requests.SecretStatus(ctx, host, stack.ID, required)
	if err != nil {
		return
	}
	for i := range declared {
		declared[i].Status = states[declared[i].Name]
	}
}

// TypeSecret writes a value by typed to the stack's host, if the stack's secrets
// are still at revision.
func (s *Service) TypeSecret(ctx context.Context, stack *store.Stack, secret string, revision int64, by string, value []byte, allowed func() error) error {
	in, err := s.evaluated(ctx, stack)
	if err != nil {
		return err
	}
	return s.Requests.TypeSecret(ctx, in, secret, revision, by, value, allowed)
}

// RewriteSecrets writes the managed secret files of a stack on this machine
// again through Brine's own agent, under the stack's lock, and starts nothing.
func (s *Service) RewriteSecrets(ctx context.Context, id store.StackID) error {
	unlock, err := s.Lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	stack, err := s.stacks.Get(id)
	if err != nil {
		return err
	}
	if stack.Host != "" {
		return hostdeploy.ErrNotDeployable
	}
	in, err := s.evaluated(ctx, stack)
	if err != nil {
		return err
	}
	return s.Requests.RewriteSecrets(ctx, in)
}
