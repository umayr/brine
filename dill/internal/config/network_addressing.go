package config

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

// Subnet mirrors the Pkl Subnet class: the addresses of one IP family on a
// managed network.
type Subnet struct {
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway"`
	IPRange string `json:"ipRange,omitempty"`
}

// Network drivers.
const (
	DriverBridge  = "bridge"
	DriverMacvlan = "macvlan"
	DriverIpvlan  = "ipvlan"
)

var driverModes = map[string][]string{
	DriverMacvlan: {"bridge", "private", "vepa", "passthru"},
	DriverIpvlan:  {"l2", "l3", "l3s"},
}

// NetworkSettings is what a managed network is created with beyond a plain
// bridge, and what an existing one must match. Field order is part of the
// config hash.
type NetworkSettings struct {
	Driver string  `json:",omitempty"` // empty for bridge
	Parent string  `json:",omitempty"`
	Mode   string  `json:",omitempty"` // set for macvlan and ipvlan
	IPv4   *Subnet `json:",omitempty"`
	IPv6   *Subnet `json:",omitempty"`
}

// Settings is nil for an external network and for a plain bridge.
func (d NetworkDeclaration) Settings() *NetworkSettings {
	if d.IsExternal() {
		return nil
	}
	s := NetworkSettings{Parent: d.Parent, IPv4: d.IPv4, IPv6: d.IPv6}
	if d.Driver != DriverBridge {
		s.Driver = d.Driver
	}
	if modes := driverModes[s.Driver]; modes != nil {
		if s.Mode = d.Mode; s.Mode == "" {
			s.Mode = modes[0]
		}
	}
	if s == (NetworkSettings{}) {
		return nil
	}
	return &s
}

// validateAddressing checks the driver, parent, mode and subnets of one
// declaration and writes its addresses in canonical form.
func validateAddressing(d *NetworkDeclaration) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("network %q: "+format, append([]any{d.Name}, args...)...)
	}
	if d.IsExternal() {
		if d.Parent != "" || d.Mode != "" || d.IPv4 != nil || d.IPv6 != nil {
			return fail("parent, mode, ipv4 and ipv6 are only valid for managed networks; an external network is never modified")
		}
		return nil
	}
	switch d.Driver {
	case "", DriverBridge:
		if d.Parent != "" || d.Mode != "" {
			return fail("parent and mode are only valid with the macvlan and ipvlan drivers")
		}
	case DriverMacvlan, DriverIpvlan:
		if d.Parent == "" || d.IPv4 == nil {
			return fail("the %s driver needs a parent interface and an ipv4 subnet", d.Driver)
		}
		if len(d.Parent) > 15 || !networkID.MatchString(d.Parent) {
			return fail("invalid parent interface %q", d.Parent)
		}
		if d.Mode != "" && !slices.Contains(driverModes[d.Driver], d.Mode) {
			return fail("%s mode %q is not one of %s", d.Driver, d.Mode, strings.Join(driverModes[d.Driver], ", "))
		}
		if d.Internal {
			return fail("internal cannot be combined with the %s driver", d.Driver)
		}
	default:
		return fail("unsupported driver %q (bridge, macvlan or ipvlan)", d.Driver)
	}
	for _, f := range []struct {
		name string
		s    *Subnet
		v6   bool
	}{{"ipv4", d.IPv4, false}, {"ipv6", d.IPv6, true}} {
		if f.s == nil {
			continue
		}
		subnet, err := netip.ParsePrefix(f.s.Subnet)
		if err != nil || subnet.Addr().Is6() != f.v6 || subnet != subnet.Masked() {
			return fail("%s.subnet %q is not an %s subnet such as %s", f.name, f.s.Subnet, f.name, map[bool]string{false: "192.168.1.0/24", true: "fd00:1::/64"}[f.v6])
		}
		f.s.Subnet = subnet.String()
		gateway, err := hostAddress(f.s.Gateway, subnet)
		if err != nil {
			return fail("%s.gateway %v", f.name, err)
		}
		f.s.Gateway = gateway.String()
		if f.s.IPRange != "" {
			r, err := netip.ParsePrefix(f.s.IPRange)
			if err != nil || r != r.Masked() || r.Bits() < subnet.Bits() || !subnet.Contains(r.Addr()) {
				return fail("%s.ipRange %q is not a range inside %s", f.name, f.s.IPRange, subnet)
			}
			f.s.IPRange = r.String()
		}
	}
	return nil
}

// hostAddress parses an address a host of the subnet can have.
func hostAddress(value string, subnet netip.Prefix) (netip.Addr, error) {
	a, err := netip.ParseAddr(value)
	if err != nil || a.Zone() != "" || !subnet.Contains(a) {
		return a, fmt.Errorf("%q is not an address in %s", value, subnet)
	}
	// The first address names the subnet; the last IPv4 one is its broadcast.
	if subnet.Addr().Is4() && subnet.Bits() < 31 && (a == subnet.Addr() || !subnet.Contains(a.Next())) || a.Is6() && a == subnet.Addr() {
		return a, fmt.Errorf("%q is the network or broadcast address of %s", value, subnet)
	}
	return a, nil
}

// validateSubnetOverlap refuses two declared networks with addresses in common:
// an engine gives a subnet to one network.
func validateSubnetOverlap(nets []NetworkDeclaration) error {
	type used struct {
		network string
		subnet  netip.Prefix
	}
	var seen []used
	for _, d := range nets {
		for _, s := range []*Subnet{d.IPv4, d.IPv6} {
			if s == nil {
				continue
			}
			p, err := netip.ParsePrefix(s.Subnet)
			if err != nil {
				continue // refused by validateAddressing
			}
			for _, u := range seen {
				if u.subnet.Overlaps(p) {
					return fmt.Errorf("network %q: subnet %s overlaps %s of network %q", d.Name, p, u.subnet, u.network)
				}
			}
			seen = append(seen, used{d.Name, p})
		}
	}
	return nil
}

// validateFixedAddresses checks the fixed addresses of every attachment of the
// services and jobs against its network and each other, and writes them in
// canonical form. What an external network holds only its engine knows, so
// planning checks that.
func validateFixedAddresses(cfg *DillConfig, decls map[string]NetworkDeclaration) error {
	addresses := map[netip.Addr]string{}
	macs := map[string]string{}
	for _, w := range cfg.StorageWorkloads() {
		svc := w.Workload
		if svc == nil {
			continue
		}
		who := serviceNamed(w.Name)
		if w.Job {
			who = jobNamed(w.Name)
		}
		// A job's workload shares its attachments, so this writes to the job.
		for i := range svc.Networks {
			a := &svc.Networks[i]
			d := decls[a.Network]
			fail := func(format string, args ...any) error {
				return fmt.Errorf("%s network %q: "+format, append([]any{who, a.Network}, args...)...)
			}
			for _, f := range []struct {
				field  string
				value  *string
				subnet *Subnet
				v6     bool
			}{{"ipv4Address", &a.IPv4Address, d.IPv4, false}, {"ipv6Address", &a.IPv6Address, d.IPv6, true}} {
				if *f.value == "" {
					continue
				}
				address, err := netip.ParseAddr(*f.value)
				if err != nil || address.Is6() != f.v6 || address.Is4In6() || address.Zone() != "" {
					return fail("invalid %s %q", f.field, *f.value)
				}
				if !d.IsExternal() {
					if f.subnet == nil {
						return fail("%s needs a managed network that declares %s", f.field, f.field[:4])
					}
					subnet, err := netip.ParsePrefix(f.subnet.Subnet)
					if err != nil {
						return fail("invalid subnet")
					}
					if _, err := hostAddress(*f.value, subnet); err != nil {
						return fail("%s %v", f.field, err)
					}
					if address.String() == f.subnet.Gateway {
						return fail("%s %s is the gateway", f.field, address)
					}
				}
				if other, ok := addresses[address]; ok {
					return fail("%s %s is also given to %s", f.field, address, other)
				}
				addresses[address], *f.value = who, address.String()
			}
			if a.MACAddress != "" {
				mac, err := net.ParseMAC(a.MACAddress)
				if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
					return fail("macAddress %q is not a unicast MAC address", a.MACAddress)
				}
				if d.Driver == DriverIpvlan {
					return fail("macAddress cannot be set on an ipvlan network, whose containers share the parent's")
				}
				a.MACAddress = mac.String()
				if other, ok := macs[a.Network+" "+a.MACAddress]; ok {
					return fail("macAddress %s is also given to %s", a.MACAddress, other)
				}
				macs[a.Network+" "+a.MACAddress] = who
			}
		}
		if err := validateReachablePorts(w.Name, svc, decls); err != nil {
			return err
		}
	}
	return nil
}

// validateReachablePorts refuses a published port no engine would forward: a
// macvlan or ipvlan container is reached at its own address.
func validateReachablePorts(name string, svc *Service, decls map[string]NetworkDeclaration) error {
	if len(svc.Networks) == 0 {
		return nil
	}
	for _, a := range svc.Networks {
		if driverModes[decls[a.Network].Driver] == nil {
			return nil
		}
	}
	ports, err := NormalizePorts(svc.Ports)
	if err != nil {
		return nil // reported by the port checks
	}
	for _, p := range ports {
		if p.Published != "" {
			return fmt.Errorf("service %q: ports cannot be published on a macvlan or ipvlan network; the container is reached at its own address", name)
		}
	}
	return nil
}
