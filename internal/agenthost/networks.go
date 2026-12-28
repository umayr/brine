package agenthost

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

var networkNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

var inContainer = engine.InContainer

// markOwnNetworks fixes the networks of Brine's own container. When which they
// are is not known, none may be removed.
func (s *Service) markOwnNetworks(ctx context.Context, networks []engine.NetworkResource) {
	var own []engine.NetworkAttachment
	unknown := s.Self == "" && inContainer()
	if s.Self != "" {
		info, err := s.Engine.InspectContainer(ctx, s.Self)
		unknown = err != nil || info.Networks == nil
		if !unknown {
			own = info.Networks
		}
	}
	for i := range networks {
		n := &networks[i]
		switch {
		case n.Fixed != "":
		case unknown:
			n.Fixed = "it may be Brine's own"
		case slices.ContainsFunc(own, func(a engine.NetworkAttachment) bool { return a.Name == n.Name }):
			n.Fixed = "Brine's own"
		}
	}
}

func (s *Service) networkManager() (engine.NetworkManager, error) {
	manager, ok := s.Engine.(engine.NetworkManager)
	if !ok {
		return nil, agentapi.NewError(agentapi.ReasonUnsupported, "this engine's networks cannot be changed")
	}
	return manager, nil
}

func (s *Service) CreateNetwork(ctx context.Context, request *agentapi.CreateNetworkRequest) (*agentapi.CreateNetworkResponse, error) {
	manager, err := s.networkManager()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if _, err := s.identify(ctx); err != nil {
		return nil, err
	}
	refused := func(format string, args ...any) (*agentapi.CreateNetworkResponse, error) {
		return &agentapi.CreateNetworkResponse{Outcome: agentapi.NetworkOutcome_NETWORK_OUTCOME_REFUSED, Reason: fmt.Sprintf(format, args...)}, nil
	}
	spec := engine.NetworkSpec{Name: request.GetName(), Subnet: request.GetSubnet(), Gateway: request.GetGateway(), Internal: request.GetInternal(), IPv6: request.GetIpv6()}
	if !networkNamePattern.MatchString(spec.Name) || engine.ReservedNetworkName(spec.Name) {
		return refused("a name is up to 63 letters, digits, _ . or -, starts with a letter or digit, and is not one the engine keeps")
	}
	subnet, err := checkAddressing(spec.Subnet, spec.Gateway)
	if err != nil {
		return refused("%s", err)
	}
	var chooseFrom netip.Prefix
	if spec.Subnet == "" && request.GetRange() != "" {
		if chooseFrom, err = netip.ParsePrefix(request.GetRange()); err != nil || !chooseFrom.Addr().Is4() {
			return refused("the range for new networks is not an IPv4 subnet")
		}
	}

	s.networks.Lock()
	defer s.networks.Unlock()
	networks := s.Engine.ReadResourceInventory(ctx).Networks
	if networks == nil {
		return refused("the host's networks could not be read")
	}
	if slices.ContainsFunc(networks, func(n engine.NetworkResource) bool { return n.Name == spec.Name }) {
		return refused("the host already has a network %s", spec.Name)
	}
	if subnet.IsValid() || chooseFrom.IsValid() {
		if s.Self == "" && inContainer() {
			return refused("the host's routes could not be read; leave the subnet to the engine")
		}
		routes, err := manager.HostRoutes(ctx, s.Self)
		if err != nil {
			s.logf("reading the host's routes: %v", err)
			return refused("the host's routes could not be read, so no subnet can be checked")
		}
		taken := func(p netip.Prefix) string {
			for _, n := range networks {
				for _, text := range n.Subnets {
					if have, err := netip.ParsePrefix(text); err == nil && have.Overlaps(p) {
						return fmt.Sprintf("network %s (%s)", n.Name, have)
					}
				}
			}
			for _, r := range routes {
				if r.Prefix.Overlaps(p) {
					return fmt.Sprintf("the host's route %s on %s", r.Prefix, r.Interface)
				}
			}
			return ""
		}
		if subnet.IsValid() {
			if with := taken(subnet); with != "" {
				return refused("subnet %s overlaps %s", subnet, with)
			}
		} else if free := freeSubnet(chooseFrom.Masked(), taken); free != "" {
			spec.Subnet = free
		} else {
			return refused("no subnet of %s is free", chooseFrom.Masked())
		}
	}
	if err := s.makeNetwork(ctx, manager, spec); err != nil {
		s.logf("making network %s: %v", spec.Name, err)
		if errors.As(err, new(host.RangeError)) {
			return refused("%s", err)
		}
		// The engine may have made it before it failed to say so.
		after := s.Engine.ReadResourceInventory(ctx).Networks
		if after == nil || slices.ContainsFunc(after, func(n engine.NetworkResource) bool { return n.Name == spec.Name }) {
			return &agentapi.CreateNetworkResponse{}, nil
		}
		return refused("the engine did not create it; the agent's log says why")
	}
	return &agentapi.CreateNetworkResponse{Outcome: agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE}, nil
}

// makeNetwork makes spec. One without a subnet, when the engine has no address
// range left, gets one of the agent's own network range, as a deploy's does.
func (s *Service) makeNetwork(ctx context.Context, manager engine.NetworkManager, spec engine.NetworkSpec) error {
	if spec.Subnet != "" {
		return manager.CreateNetwork(ctx, spec)
	}
	picked, err := host.CreateInRange(s.NetworkRange, func() ([]netip.Prefix, error) {
		networks := s.Engine.ReadResourceInventory(ctx).Networks
		if networks == nil {
			return nil, errors.New("the host's networks could not be read")
		}
		var taken []netip.Prefix
		for _, n := range networks {
			for _, text := range n.Subnets {
				if p, err := netip.ParsePrefix(text); err == nil {
					taken = append(taken, p)
				}
			}
		}
		return taken, nil
	}, func(free netip.Prefix) error {
		if free.IsValid() {
			spec.Subnet, spec.Gateway = free.String(), free.Addr().Next().String()
		}
		return manager.CreateNetwork(ctx, spec)
	})
	if picked.IsValid() {
		s.logf("network %s: the engine had no address range left, so it took %s", spec.Name, picked)
	}
	return err
}

func (s *Service) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// checkAddressing returns the subnet asked for, or the zero one for none.
func checkAddressing(subnet, gateway string) (netip.Prefix, error) {
	var none netip.Prefix
	if subnet == "" {
		if gateway != "" {
			return none, errors.New("a gateway needs a subnet")
		}
		return none, nil
	}
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || p != p.Masked() || p.Bits() < 8 || p.Bits() > 29 {
		return none, errors.New("a subnet is an IPv4 network from /8 to /29, such as 10.20.0.0/24")
	}
	if gateway != "" {
		g, err := netip.ParseAddr(gateway)
		// The first address is the network's and the last its broadcast.
		if err != nil || !p.Contains(g) || g == p.Addr() || !p.Contains(g.Next()) {
			return none, fmt.Errorf("the gateway is an address inside %s", p)
		}
	}
	return p, nil
}

// freeSubnet is the first /24 of from that nothing has taken, or all of from
// when it is smaller, or "".
func freeSubnet(from netip.Prefix, taken func(netip.Prefix) string) string {
	size := max(from.Bits(), 24)
	base := from.Addr().As4()
	first := binary.BigEndian.Uint32(base[:])
	for i := range uint32(1) << (size - from.Bits()) {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], first+i<<(32-size))
		if p := netip.PrefixFrom(netip.AddrFrom4(a), size); taken(p) == "" {
			return p.String()
		}
	}
	return ""
}

func (s *Service) RemoveNetwork(ctx context.Context, request *agentapi.RemoveNetworkRequest) (*agentapi.RemoveNetworkResponse, error) {
	manager, err := s.networkManager()
	if err != nil {
		return nil, err
	}
	if request.GetId() == "" || request.GetName() == "" {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a network's ID and name are required")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if _, err := s.identify(ctx); err != nil {
		return nil, err
	}
	refused := func(reason string) (*agentapi.RemoveNetworkResponse, error) {
		return &agentapi.RemoveNetworkResponse{Outcome: agentapi.NetworkOutcome_NETWORK_OUTCOME_REFUSED, Reason: reason}, nil
	}
	s.networks.Lock()
	defer s.networks.Unlock()
	// No deploy may start while it is looked at and removed.
	deploying, err := s.deployer()
	if err != nil {
		return refused("Dill is not ready on this host")
	}
	release, err := deploying.Deployer.HoldApplies()
	var failure *host.Error
	switch {
	case errors.As(err, &failure) && failure.Reason == host.ReasonStackBusy:
		return refused("a deploy is running on this host")
	case err != nil:
		return refused("whether a deploy is running is not known")
	}
	defer release()
	inventory := s.Engine.ReadResourceInventory(ctx)
	if inventory.Networks == nil || !inventory.AttachmentsComplete {
		return refused("which containers are attached is not known")
	}
	s.markOwnNetworks(ctx, inventory.Networks)
	at := slices.IndexFunc(inventory.Networks, func(n engine.NetworkResource) bool { return n.ID == request.GetId() })
	if at < 0 || inventory.Networks[at].Name != request.GetName() {
		return refused("it is no longer on the host")
	}
	switch n := inventory.Networks[at]; {
	case n.Fixed != "":
		return refused(n.Fixed)
	case len(n.Containers) > 0:
		return refused("in use by " + strings.Join(n.Containers, ", "))
	case !n.MadeByBrine && request.GetConfirm() != n.Name:
		return refused("Brine did not make it, so its name has to be typed")
	}
	switch err := manager.RemoveNetwork(ctx, request.GetId()); {
	case err == nil:
		return &agentapi.RemoveNetworkResponse{Outcome: agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE}, nil
	case cerrdefs.IsNotFound(err):
		return refused("it is no longer on the host")
	case cerrdefs.IsConflict(err), cerrdefs.IsPermissionDenied(err):
		return refused("the engine says it is in use")
	default:
		s.logf("removing network %s: %v", request.GetName(), err)
		return &agentapi.RemoveNetworkResponse{}, nil
	}
}
