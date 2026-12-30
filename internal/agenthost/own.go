package agenthost

import (
	"context"
	"slices"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// The agent cannot finish a request that stops its own container, and nothing
// is left to start it again. So it refuses one for the stack it runs in.

// moveOwnStack is why a move of that stack is refused.
const moveOwnStack = "own_stack"

// ownStop says why stack must not be stopped, or "" when the agent does not run
// in it. stops tells whether the request stops the service given, and every
// service for "". It is asked only when the answer matters.
func (s *Service) ownStop(ctx context.Context, stack string, stops func(service string) (bool, error)) (string, error) {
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

// ownRefusal refuses a request that would stop the agent's own container. Dill's
// plan says what it stops, which can be more than the services it names.
func (s *Service) ownRefusal(ctx context.Context, request host.Request, plan func() (host.Plan, error)) (*agentapi.Refusal, error) {
	if !slices.Contains([]host.Action{host.Stop, host.Restart, host.Down, host.Teardown, host.Save}, request.Action) {
		return nil, nil
	}
	why, err := s.ownStop(ctx, request.Stack, func(service string) (bool, error) {
		planned, err := plan()
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(planned.Changes, func(c host.Change) bool {
			return c.Resource.Kind == host.Container && (service == "" || c.Resource.Service == service) &&
				(c.Verb == host.VerbStop || c.Verb == host.VerbRestart || c.Verb == host.VerbRemove)
		}), nil
	})
	if err != nil || why == "" {
		return nil, err
	}
	// Pages show the words of this reason as they are.
	return &agentapi.Refusal{Reason: string(host.ReasonInvalidRequest), Detail: why}, nil
}
