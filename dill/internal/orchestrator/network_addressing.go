package orchestrator

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings"
	podmannetwork "github.com/containers/podman/v5/pkg/bindings/network"
	dockertypes "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/versions"
	"github.com/umayr/brine/dill/internal/config"
	nettypes "go.podman.io/common/libnetwork/types"
)

// addressingLabel records the subnets a managed network was declared with, so
// that taking one out of the recipe is seen too.
const addressingLabel = "dill.ipam"

func addressing(s *config.NetworkSettings) string {
	if s == nil {
		return ""
	}
	var out []string
	for _, f := range []struct {
		name string
		s    *config.Subnet
	}{{"ipv4", s.IPv4}, {"ipv6", s.IPv6}} {
		if f.s != nil {
			out = append(out, f.name+" "+describeSubnet(*f.s))
		}
	}
	return strings.Join(out, ", ")
}

func describeSubnet(s config.Subnet) string {
	out := "subnet " + s.Subnet + " gateway " + s.Gateway
	if s.IPRange != "" {
		out += " ipRange " + s.IPRange
	}
	return out
}

// networkDifferences says how an existing managed network differs from its
// declaration, apart from internal and the ownership labels.
func networkDifferences(n *networkEvidence, want *config.NetworkSettings) []string {
	var out []string
	differs := func(what, have, declared string) {
		if have != declared {
			out = append(out, fmt.Sprintf("%s is %s, the recipe says %s", what, orNone(have), orNone(declared)))
		}
	}
	var s config.NetworkSettings
	if want != nil {
		s = *want
	}
	driver := s.Driver
	if driver == "" {
		driver = config.DriverBridge
	}
	have := n.driver
	if have == "" {
		have = config.DriverBridge
	}
	differs("driver", have, driver)
	if s.Driver != "" && have == driver {
		differs("parent", n.parent, s.Parent)
		mode := n.mode
		if mode == "" {
			mode = config.NetworkDeclaration{Ownership: config.NetworkManaged, Driver: driver}.Settings().Mode
		}
		differs("mode", mode, s.Mode)
	}
	if recorded := n.labels[addressingLabel]; recorded != addressing(want) {
		differs("the subnets it was created with", recorded, addressing(want))
	}
	if want == nil {
		return out
	}
	for _, f := range []struct {
		name string
		s    *config.Subnet
		v6   bool
	}{{"ipv4", s.IPv4, false}, {"ipv6", s.IPv6, true}} {
		var found []string
		for _, have := range n.subnets {
			if strings.Contains(have.Subnet, ":") == f.v6 {
				found = append(found, describeSubnet(have))
			}
		}
		switch {
		case f.s != nil:
			differs(f.name, strings.Join(found, " and "), describeSubnet(*f.s))
		case f.v6:
			differs(f.name, strings.Join(found, " and "), "")
		}
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// parentMissing reports a parent interface that is not on the host. Only a
// process in the engine's network namespace can see that; elsewhere the engine
// refuses when the network is created, before any container is changed.
func parentMissing(ctx context.Context, e networkAPI, parent string) bool {
	if !SharesHostNetwork(ctx, e) {
		return false
	}
	_, err := net.InterfaceByName(parent)
	return err != nil
}

// freeSubnets refuses a subnet that a network of the engine already has.
func freeSubnets(ctx context.Context, e networkAPI, name string, want *config.NetworkSettings) error {
	if want.IPv4 == nil && want.IPv6 == nil {
		return nil
	}
	all, err := e.networkSubnets(ctx)
	if err != nil {
		return fmt.Errorf("cannot list networks: %w", err)
	}
	for _, s := range []*config.Subnet{want.IPv4, want.IPv6} {
		if s == nil {
			continue
		}
		subnet, err := netip.ParsePrefix(s.Subnet)
		if err != nil {
			return fmt.Errorf("invalid subnet %q", s.Subnet)
		}
		for _, other := range slices.Sorted(slices.Values(all[subnet.Addr().Is6()])) {
			network, have, _ := strings.Cut(other, " ")
			if p, err := netip.ParsePrefix(have); err == nil && network != name && p.Overlaps(subnet) {
				return fmt.Errorf("network %q: subnet %s overlaps %s of the engine's network %q; an engine gives a subnet to one network, so declare that one external or use another subnet", name, subnet, p, network)
			}
		}
	}
	return nil
}

// CheckNetworkAddressing refuses, before any change, what this engine cannot do
// with a service's attachments: macvlan and ipvlan on a rootless engine, a MAC
// address on an old one, and a fixed address outside an external network.
func (d *DockerEngine) CheckNetworkAddressing(ctx context.Context, service string, nets []config.ResolvedNetwork) error {
	for _, r := range nets {
		if err := externalHolds(ctx, d, service, r); err != nil {
			return err
		}
		if r.Settings != nil && r.Settings.Driver != "" {
			info, err := d.cli.Info(ctx)
			if err != nil {
				return fmt.Errorf("cannot tell whether the engine is rootless: %w", err)
			}
			if slices.ContainsFunc(info.SecurityOptions, func(o string) bool { return strings.Contains(o, "rootless") }) {
				return addressingLimit(service, "rootless Docker cannot attach containers to the host's %s interface; %s needs a rootful engine", r.Settings.Parent, r.Settings.Driver)
			}
		}
		if r.MACAddress != "" {
			v, err := d.cli.ServerVersion(ctx)
			if err != nil {
				return fmt.Errorf("cannot determine the Docker version: %w", err)
			}
			if versions.LessThan(v.APIVersion, "1.44") {
				return addressingLimit(service, "macAddress needs Docker 25 or newer (server is Docker %s)", v.Version)
			}
		}
	}
	return nil
}

// CheckNetworkAddressing is DockerEngine.CheckNetworkAddressing for Podman.
func (p *PodmanEngine) CheckNetworkAddressing(ctx context.Context, service string, nets []config.ResolvedNetwork) error {
	for _, r := range nets {
		if err := externalHolds(ctx, p, service, r); err != nil {
			return err
		}
		if r.Settings == nil || r.Settings.Driver == "" {
			continue
		}
		rootless, err := p.rootless(ctx)
		if err != nil {
			return err
		}
		if rootless {
			return addressingLimit(service, "rootless Podman cannot attach containers to the host's %s interface; %s needs a rootful engine", r.Settings.Parent, r.Settings.Driver)
		}
		if v := bindings.ServiceVersion(p.conn); v == nil || v.Major < 5 {
			return addressingLimit(service, "the %s driver needs Podman 5 or newer", r.Settings.Driver)
		}
	}
	return nil
}

func addressingLimit(service, format string, args ...any) error {
	message := fmt.Sprintf("service %q: "+format, append([]any{service}, args...)...)
	return &CapabilityError{Limits: []CapabilityLimit{{ID: LimitNetworkAddressing, Service: service, Message: message}}}
}

// externalHolds checks a fixed address against the subnets of an external
// network. A missing network is reported by PlanNetwork.
func externalHolds(ctx context.Context, e networkAPI, service string, r config.ResolvedNetwork) error {
	if !r.External || r.IPv4Address == "" && r.IPv6Address == "" {
		return nil
	}
	n, err := e.inspectDeclaredNetwork(ctx, r.EngineName)
	if err != nil {
		return fmt.Errorf("cannot inspect network %q: %w", r.EngineName, err)
	}
	if n == nil {
		return nil
	}
	for _, value := range []string{r.IPv4Address, r.IPv6Address} {
		if value == "" {
			continue
		}
		address, err := netip.ParseAddr(value)
		if err != nil {
			return fmt.Errorf("invalid address %q", value)
		}
		var holds bool
		for _, s := range n.subnets {
			subnet, err := netip.ParsePrefix(s.Subnet)
			if err == nil && subnet.Contains(address) {
				if s.Gateway == address.String() {
					return fmt.Errorf("service %q: %s is the gateway of network %q", service, address, r.EngineName)
				}
				holds = true
			}
		}
		if !holds {
			return fmt.Errorf("service %q: external network %q has no subnet that holds %s", service, r.EngineName, address)
		}
	}
	return nil
}

// EnsureAddressedNetworks creates the networks among nets that declare a driver
// or subnets. It runs before any container is changed, so that an engine that
// refuses one leaves the stack as it was.
func (d *DockerEngine) EnsureAddressedNetworks(ctx context.Context, stack string, nets []config.ResolvedNetwork) error {
	d.networkMu.Lock()
	defer d.networkMu.Unlock()
	return ensureDeclaredNetworks(ctx, d, stack, nets)
}

// EnsureAddressedNetworks is DockerEngine.EnsureAddressedNetworks for Podman.
func (p *PodmanEngine) EnsureAddressedNetworks(ctx context.Context, stack string, nets []config.ResolvedNetwork) error {
	p.networkMu.Lock()
	defer p.networkMu.Unlock()
	return ensureDeclaredNetworks(ctx, p, stack, nets)
}

// Docker's option for the mode of each driver.
var dockerModeOption = map[string]string{config.DriverMacvlan: "macvlan_mode", config.DriverIpvlan: "ipvlan_mode"}

func dockerNetworkOptions(labels map[string]string, internal bool, s *config.NetworkSettings) dockertypes.CreateOptions {
	out := dockertypes.CreateOptions{Driver: config.DriverBridge, Internal: internal, Labels: labels}
	if s == nil {
		return out
	}
	if s.Driver != "" {
		out.Driver = s.Driver
		out.Options = map[string]string{"parent": s.Parent, dockerModeOption[s.Driver]: s.Mode}
	}
	ipv6 := s.IPv6 != nil
	out.EnableIPv6 = &ipv6
	ipam := &dockertypes.IPAM{}
	for _, f := range []*config.Subnet{s.IPv4, s.IPv6} {
		if f != nil {
			ipam.Config = append(ipam.Config, dockertypes.IPAMConfig{Subnet: f.Subnet, Gateway: f.Gateway, IPRange: f.IPRange})
		}
	}
	if len(ipam.Config) > 0 {
		out.IPAM = ipam
	}
	return out
}

func dockerEvidence(n dockertypes.Inspect) *networkEvidence {
	out := &networkEvidence{id: n.ID, name: n.Name, driver: n.Driver, internal: n.Internal, labels: n.Labels,
		parent: n.Options["parent"], mode: n.Options[dockerModeOption[n.Driver]]}
	for _, c := range n.IPAM.Config {
		gateway, _, _ := strings.Cut(c.Gateway, "/")
		out.subnets = append(out.subnets, config.Subnet{Subnet: c.Subnet, Gateway: gateway, IPRange: c.IPRange})
	}
	return out
}

func (d *DockerEngine) networkSubnets(ctx context.Context) (map[bool][]string, error) {
	list, err := d.cli.NetworkList(ctx, dockertypes.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[bool][]string{}
	for _, n := range list {
		for _, c := range n.IPAM.Config {
			v6 := strings.Contains(c.Subnet, ":")
			out[v6] = append(out[v6], n.Name+" "+c.Subnet)
		}
	}
	return out, nil
}

func (p *PodmanEngine) networkSubnets(ctx context.Context) (map[bool][]string, error) {
	list, err := podmannetwork.List(p.operationContext(ctx), nil)
	if err != nil {
		return nil, err
	}
	out := map[bool][]string{}
	for _, n := range list {
		for _, s := range n.Subnets {
			v6 := s.Subnet.IP.To4() == nil
			out[v6] = append(out[v6], n.Name+" "+s.Subnet.String())
		}
	}
	return out, nil
}

// leaseRange is the first and last address Podman hands out of an ipRange.
func leaseRange(subnet, ipRange netip.Prefix) (first, last netip.Addr) {
	end := func(p netip.Prefix) netip.Addr {
		b := p.Addr().AsSlice()
		for i := p.Bits(); i < len(b)*8; i++ {
			b[i/8] |= 0x80 >> (i % 8)
		}
		a, _ := netip.AddrFromSlice(b)
		return a
	}
	first, last = ipRange.Addr(), end(ipRange)
	if first == subnet.Addr() {
		first = first.Next()
	}
	if last.Is4() && last == end(subnet) {
		last = last.Prev()
	}
	return first, last
}

// leasedRange is the ipRange a lease range was made from, or its two ends.
func leasedRange(subnet netip.Prefix, r *nettypes.LeaseRange) string {
	if r == nil {
		return ""
	}
	first, _ := netip.AddrFromSlice(r.StartIP)
	last, _ := netip.AddrFromSlice(r.EndIP)
	first, last = first.Unmap(), last.Unmap()
	for bits := last.BitLen(); bits >= subnet.Bits(); bits-- {
		p, err := last.Prefix(bits)
		if err != nil {
			break
		}
		if a, b := leaseRange(subnet, p); a == first && b == last {
			return p.String()
		}
	}
	return first.String() + "-" + last.String()
}

func podmanNetworkSpec(name string, labels map[string]string, internal bool, s *config.NetworkSettings) (*nettypes.Network, error) {
	out := &nettypes.Network{Name: name, Driver: config.DriverBridge, DNSEnabled: true, Internal: internal, Labels: labels}
	if s == nil {
		return out, nil
	}
	if s.Driver != "" {
		// Podman has no DNS on these.
		out.Driver, out.NetworkInterface, out.DNSEnabled = s.Driver, s.Parent, false
		out.Options = map[string]string{"mode": s.Mode}
	}
	out.IPv6Enabled = s.IPv6 != nil
	for _, f := range []*config.Subnet{s.IPv4, s.IPv6} {
		if f == nil {
			continue
		}
		subnet, err := netip.ParsePrefix(f.Subnet)
		if err != nil {
			return nil, fmt.Errorf("invalid subnet %q", f.Subnet)
		}
		n, err := nettypes.ParseCIDR(f.Subnet)
		if err != nil {
			return nil, fmt.Errorf("invalid subnet %q", f.Subnet)
		}
		add := nettypes.Subnet{Subnet: n, Gateway: net.ParseIP(f.Gateway)}
		if f.IPRange != "" {
			r, err := netip.ParsePrefix(f.IPRange)
			if err != nil {
				return nil, fmt.Errorf("invalid ipRange %q", f.IPRange)
			}
			first, last := leaseRange(subnet, r)
			add.LeaseRange = &nettypes.LeaseRange{StartIP: first.AsSlice(), EndIP: last.AsSlice()}
		}
		out.Subnets = append(out.Subnets, add)
	}
	return out, nil
}

func podmanEvidence(n nettypes.Network) *networkEvidence {
	out := &networkEvidence{id: n.ID, name: n.Name, driver: n.Driver, internal: n.Internal, labels: n.Labels, mode: n.Options["mode"]}
	// On a bridge network the interface is the bridge itself.
	if n.Driver != config.DriverBridge {
		out.parent = n.NetworkInterface
	}
	for _, s := range n.Subnets {
		have := config.Subnet{Subnet: s.Subnet.String()}
		if len(s.Gateway) > 0 {
			have.Gateway = s.Gateway.String()
		}
		if p, err := netip.ParsePrefix(have.Subnet); err == nil {
			have.IPRange = leasedRange(p, s.LeaseRange)
		}
		out.subnets = append(out.subnets, have)
	}
	return out
}
