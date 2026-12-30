package agenthost

import (
	"context"
	"slices"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// The agent cannot finish a request that stops or replaces its own container,
// and nothing is left to start it again. So it refuses one for the stack it runs
// in.

// moveOwnStack is why a move of that stack is refused.
const moveOwnStack = "own_stack"

// ownStop says why stack must not be stopped, or "" when the agent does not run
// in it. stops tells whether the request stops the service given, and every
// service for "". It is asked only when the answer matters. replaces picks the
// words for a request that would put another container in its place.
func (s *Service) ownStop(ctx context.Context, stack string, replaces bool, stops func(service string) (bool, error)) (string, error) {
	if s.Self == "" {
		return "", nil
	}
	inspecting, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	info, err := s.Engine.InspectContainer(inspecting, s.Self)
	if cerrdefs.IsNotFound(err) {
		return "", nil // it runs on another engine, so no stack of this one holds it
	}
	known := err == nil && info != nil
	var service string
	if known {
		if info.Labels["dill.stack"] != stack {
			return "", nil
		}
		service = info.Labels["dill.service"]
	}
	if does, err := stops(service); err != nil || !does {
		return "", err
	}
	// Brine's own agent is the one that deploys from Brine's data folder.
	switch {
	case known && replaces:
		return s.ownReplaced(), nil
	case replaces && s.OwnDataFolder:
		return "Brine cannot inspect its own container, so it cannot tell whether this replaces it", nil
	case replaces:
		return "The Brine agent cannot inspect its own container, so it cannot tell whether this replaces it", nil
	case known && s.OwnDataFolder:
		return "This stack runs Brine; it cannot stop or restart itself", nil
	case known:
		return "This stack runs the Brine agent; stop or restart it on the host", nil
	case s.OwnDataFolder:
		return "Brine cannot inspect its own container, so it does not stop or restart stacks", nil
	default:
		return "The Brine agent cannot inspect its own container; stop or restart the stack on the host", nil
	}
}

// ownReplaced are the words for a request that replaces the container.
func (s *Service) ownReplaced() string {
	if s.OwnDataFolder {
		return "Brine cannot replace its own container; run dill up in a one-off container with its data, as the upgrade page shows"
	}
	return "The Brine agent cannot replace its own container; run dill up in a one-off container with its data, as the upgrade page shows"
}

// ownRefusal refuses a request that would stop or replace the agent's own
// container. Dill's plan says what it stops, which can be more than the services
// it names.
func (s *Service) ownRefusal(ctx context.Context, request host.Request, plan func() (host.Plan, error)) (*agentapi.Refusal, error) {
	replaces := request.Action == host.Up || request.Action == host.Recover
	if !replaces && !slices.Contains([]host.Action{host.Stop, host.Restart, host.Down, host.Teardown, host.Save}, request.Action) {
		return nil, nil
	}
	// A container that is taken over is not of the stack yet.
	if s.Self != "" && slices.Contains(request.TakeOver, s.Self) {
		return &agentapi.Refusal{Reason: string(host.ReasonInvalidRequest), Detail: s.ownReplaced()}, nil
	}
	why, err := s.ownStop(ctx, request.Stack, replaces, func(service string) (bool, error) {
		planned, err := plan()
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(planned.Changes, func(c host.Change) bool {
			return c.Resource.Kind == host.Container && (service == "" || c.Resource.Service == service) &&
				// A recover can remove the other container of the service.
				(c.Container == nil || c.Container.ID == s.Self) &&
				slices.Contains([]host.Verb{host.VerbStop, host.VerbRestart, host.VerbRemove, host.VerbRecreate}, c.Verb)
		}), nil
	})
	if err != nil || why == "" {
		return nil, err
	}
	// Pages show the words of this reason as they are.
	return &agentapi.Refusal{Reason: string(host.ReasonInvalidRequest), Detail: why}, nil
}
