package hostdeploy

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// ErrNetworksUnsupported is a host whose agent predates making and removing
// networks.
var ErrNetworksUnsupported = errors.New("this host's agent cannot make or remove networks; update this host's agent")

// networkWait bounds one change: the host allows itself two minutes.
const networkWait = 150 * time.Second

// Networks says whether the host's agent can make and remove them, and returns
// the ID of its engine.
func (s *Service) Networks(ctx context.Context, host string) (engineID string, err error) {
	_, d, err := s.networkClient(ctx, host)
	return d.GetEngine().GetId(), err
}

func (s *Service) networkClient(ctx context.Context, host string) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, nil, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	switch {
	case err != nil:
		return nil, nil, err
	case !slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_NETWORKS):
		return nil, d, ErrNetworksUnsupported
	case d.GetAccess() != agentapi.Access_ACCESS_DEPLOY:
		return nil, d, ErrReadOnlyHost
	}
	return c, d, nil
}

// NetworkChange is what became of making or removing a network. Neither Done
// nor Refused means that it is not known.
type NetworkChange struct {
	Done    bool
	Refused string
}

func networkChange(outcome agentapi.NetworkOutcome, reason string) NetworkChange {
	switch outcome {
	case agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE:
		return NetworkChange{Done: true}
	case agentapi.NetworkOutcome_NETWORK_OUTCOME_REFUSED:
		return NetworkChange{Refused: reason}
	}
	return NetworkChange{}
}

// CreateNetwork asks the host to make a network. An error means that nothing
// was sent, unless it is from the call itself.
func (s *Service) CreateNetwork(ctx context.Context, host string, request *agentapi.CreateNetworkRequest) (NetworkChange, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), networkWait)
	defer cancel()
	c, _, err := s.networkClient(ctx, host)
	if err != nil {
		return NetworkChange{Refused: err.Error()}, err
	}
	answer, err := c.CreateNetwork(ctx, request)
	if err != nil {
		return NetworkChange{}, err
	}
	return networkChange(answer.GetOutcome(), answer.GetReason()), nil
}

// RemoveNetwork asks the host to remove a network that no stack of stacks, those
// whose target is the host, names as external.
func (s *Service) RemoveNetwork(ctx context.Context, host string, request *agentapi.RemoveNetworkRequest, stacks map[string]time.Time) (NetworkChange, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), networkWait)
	defer cancel()
	c, d, err := s.networkClient(ctx, host)
	if err != nil {
		return NetworkChange{Refused: err.Error()}, err
	}
	named, err := s.ExternalNetworks(d.GetEngine().GetId(), stacks)
	if err != nil {
		return NetworkChange{Refused: "Brine could not read its deploy records, so which stacks name it is not known"}, err
	}
	if by := named[request.GetName()]; len(by) > 0 {
		return NetworkChange{Refused: "named as external by " + strings.Join(by, ", ")}, nil
	}
	answer, err := c.RemoveNetwork(ctx, request)
	if err != nil {
		return NetworkChange{}, err
	}
	return networkChange(answer.GetOutcome(), answer.GetReason()), nil
}

// externalNames remembers what a stack's records name, until they change: the
// Networks page asks every few seconds.
type externalNames struct {
	mu    sync.Mutex
	cache map[string]namedAt
}

type namedAt struct {
	stamp, born time.Time
	names       []string
}

// ExternalNetworks says which of stacks name each network of an engine as
// external: in its last deploy that succeeded, or in a plan or deploy since.
// What a recipe names that was never planned there is not known.
func (s *Service) ExternalNetworks(engineID string, stacks map[string]time.Time) (map[string][]string, error) {
	out := map[string][]string{}
	for stack, born := range stacks {
		names, err := s.externalOf(engineID, stack, born)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			out[name] = append(out[name], stack)
		}
	}
	for _, by := range out {
		slices.Sort(by)
	}
	return out, nil
}

func (s *Service) externalOf(engineID, stack string, born time.Time) ([]string, error) {
	stamp, err := s.Store.Stamp(stack)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key := engineID + "/" + stack
	s.external.mu.Lock()
	defer s.external.mu.Unlock()
	if c, ok := s.external.cache[key]; ok && c.stamp.Equal(stamp) && c.born.Equal(born) {
		return c.names, nil
	}
	records, err := s.Store.ListSince(stack, born)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range records { // newest first
		if r.EngineID != engineID {
			continue
		}
		if len(r.Plan) > 0 {
			plan, err := PlanOf(r)
			if err != nil {
				return nil, err
			}
			for _, c := range plan.GetChanges() {
				if c.GetExternal() && c.GetResource().GetKind() == "network" {
					names = append(names, c.GetResource().GetName())
				}
			}
		}
		if IsDeploy(r.ActionName()) && r.Succeeded() {
			break // what came before it is replaced
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if s.external.cache == nil {
		s.external.cache = map[string]namedAt{}
	}
	// A folder changed this recently is read again, as its time may not move.
	if time.Since(stamp) > 2*time.Second {
		s.external.cache[key] = namedAt{stamp, born, names}
	} else {
		delete(s.external.cache, key)
	}
	return names, nil
}
