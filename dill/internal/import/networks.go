package importer

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// attachment is a translated service-level network reference.
type attachment struct {
	network         string
	aliases         []string
	ipv4, ipv6, mac string
}

// parseNetworks translates top-level Compose networks. Only `external: true`
// (optionally with `name:`), and bridge networks created by Dill (optionally
// with a fixed `name:`, `internal: true` and `ipam` subnets), are accepted;
// driver_opts, labels, attachable and every other key are rejected, as are
// non-bridge drivers: a macvlan or ipvlan parent is one of the driver_opts. `default` may only be null or empty and maps to the implicit stack
// network, which is not emitted as a declaration.
func parseNetworks(n *yaml.Node) ([]config.NetworkDeclaration, error) {
	if n == nil {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, problem(n, "networks must be a mapping")
	}
	var out []config.NetworkDeclaration
	engineNames := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, v := n.Content[i], n.Content[i+1]
		if key.Tag != "!!str" || !serviceName.MatchString(key.Value) {
			return nil, problem(key, "invalid network name")
		}
		if key.Value == config.DefaultNetwork {
			if !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") && !(v.Kind == yaml.MappingNode && len(v.Content) == 0) {
				return nil, problem(v, "the default network cannot be customized; only an empty definition maps to the implicit stack network")
			}
			continue
		}
		d := config.NetworkDeclaration{Name: key.Value, Ownership: config.NetworkManaged}
		if !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
			fields, err := mapping(v, "network", "external", "name", "driver", "internal", "ipam", "enable_ipv6")
			if err != nil {
				return nil, err
			}
			if f := fields["external"]; f != nil {
				if f.Kind != yaml.ScalarNode || f.Tag != "!!bool" || (f.Value != "true" && f.Value != "false") {
					return nil, problem(f, "external must be a boolean")
				}
				if f.Value == "true" {
					d.Ownership = config.NetworkExternal
				}
			}
			if f := fields["name"]; f != nil {
				name, err := literal(f, "network name")
				if err != nil || !serviceName.MatchString(name) {
					return nil, problem(f, "invalid network name")
				}
				// A managed Compose name is a fixed engine name even when it equals the key.
				if name != d.Name || !d.IsExternal() {
					d.EngineName = name
				}
			}
			if f := fields["internal"]; f != nil {
				if f.Kind != yaml.ScalarNode || f.Tag != "!!bool" || (f.Value != "true" && f.Value != "false") {
					return nil, problem(f, "internal must be a boolean")
				}
				if f.Value == "true" {
					if d.IsExternal() {
						return nil, problem(f, "internal is not supported on external networks")
					}
					d.Internal = true
				}
			}
			if f := fields["driver"]; f != nil {
				driver, err := literal(f, "network driver")
				if err != nil || driver != "bridge" {
					return nil, problem(f, "only the bridge network driver is converted; write a macvlan or ipvlan network, with its parent, in the recipe")
				}
				if d.IsExternal() {
					return nil, problem(f, "external networks must not set a driver")
				}
				d.Driver = driver
			}
			if err := parseIPAM(fields["ipam"], fields["enable_ipv6"], &d); err != nil {
				return nil, err
			}
		}
		if d.IsExternal() || d.EngineName != "" {
			engine := d.Name
			if d.EngineName != "" {
				engine = d.EngineName
			}
			if engineNames[engine] {
				return nil, problem(key, "duplicate network name")
			}
			engineNames[engine] = true
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// parseIPAM reads the subnets of a network Dill creates. A gateway Compose
// leaves to the engine is written as the subnet's first address, which both
// engines pick.
func parseIPAM(ipam, ipv6 *yaml.Node, d *config.NetworkDeclaration) error {
	if ipv6 != nil && (ipv6.Tag != "!!bool" || ipv6.Value != "true" && ipv6.Value != "false") {
		return problem(ipv6, "enable_ipv6 must be a boolean")
	}
	if ipam != nil {
		if d.IsExternal() {
			return problem(ipam, "ipam is not supported on external networks")
		}
		fields, err := mapping(ipam, "ipam", "driver", "config")
		if err != nil {
			return err
		}
		if f := fields["driver"]; f != nil && f.Value != "default" {
			return problem(f, "only the default ipam driver is supported")
		}
		list := fields["config"]
		if list == nil || list.Kind != yaml.SequenceNode {
			return problem(ipam, "ipam.config must be a list")
		}
		for _, item := range list.Content {
			entry, err := mapping(item, "ipam config", "subnet", "gateway", "ip_range")
			if err != nil {
				return err
			}
			var s config.Subnet
			for key, into := range map[string]*string{"subnet": &s.Subnet, "gateway": &s.Gateway, "ip_range": &s.IPRange} {
				if f := entry[key]; f != nil {
					if *into, err = literal(f, "ipam "+key); err != nil {
						return err
					}
				}
			}
			subnet, err := netip.ParsePrefix(s.Subnet)
			if err != nil {
				return problem(item, "ipam config needs a subnet in CIDR form")
			}
			if s.Gateway == "" {
				s.Gateway = subnet.Masked().Addr().Next().String()
			}
			into := &d.IPv4
			if subnet.Addr().Is6() {
				into = &d.IPv6
			}
			if *into != nil {
				return problem(item, "only one IPv4 and one IPv6 subnet per network are supported")
			}
			*into = &s
		}
	}
	if ipv6 != nil && (ipv6.Value == "true") != (d.IPv6 != nil) {
		return problem(ipv6, "enable_ipv6 must go with an IPv6 ipam subnet")
	}
	return nil
}

// parseServiceNetworks translates a service's `networks:` list or mapping.
// Per network, aliases and fixed addresses are supported; priorities and other
// attachment options are rejected.
func parseServiceNetworks(n *yaml.Node, declared []config.NetworkDeclaration) ([]attachment, error) {
	if n == nil {
		return nil, nil
	}
	known := map[string]bool{config.DefaultNetwork: true}
	for _, d := range declared {
		known[d.Name] = true
	}
	check := func(at *yaml.Node, name string, seen map[string]bool) error {
		if !serviceName.MatchString(name) || !known[name] {
			return problem(at, "service networks must reference a declared top-level network")
		}
		if seen[name] {
			return problem(at, "duplicate service network")
		}
		seen[name] = true
		return nil
	}
	seen := map[string]bool{}
	var out []attachment
	switch n.Kind {
	case yaml.SequenceNode:
		for _, item := range n.Content {
			name, err := literal(item, "network")
			if err != nil {
				return nil, err
			}
			if err := check(item, name, seen); err != nil {
				return nil, err
			}
			out = append(out, attachment{network: name})
		}
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			key, v := n.Content[i], n.Content[i+1]
			if key.Tag != "!!str" {
				return nil, problem(key, "invalid network name")
			}
			if err := check(key, key.Value, seen); err != nil {
				return nil, err
			}
			a := attachment{network: key.Value}
			if !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
				fields, err := mapping(v, "service network", "aliases", "ipv4_address", "ipv6_address", "mac_address")
				if err != nil {
					return nil, err
				}
				for key, into := range map[string]*string{"ipv4_address": &a.ipv4, "ipv6_address": &a.ipv6, "mac_address": &a.mac} {
					if f := fields[key]; f != nil {
						if *into, err = literal(f, key); err != nil {
							return nil, err
						}
					}
				}
				if al := fields["aliases"]; al != nil {
					if al.Kind != yaml.SequenceNode {
						return nil, problem(al, "aliases must be a list of strings")
					}
					aliasSeen := map[string]bool{}
					for _, item := range al.Content {
						alias, err := literal(item, "alias")
						if err != nil || !serviceName.MatchString(alias) {
							return nil, problem(item, "invalid network alias")
						}
						if aliasSeen[alias] {
							return nil, problem(item, "duplicate network alias")
						}
						aliasSeen[alias] = true
						a.aliases = append(a.aliases, alias)
					}
				}
			}
			out = append(out, a)
		}
	default:
		return nil, problem(n, "networks must be a list or mapping")
	}
	if len(out) == 0 {
		return nil, problem(n, "networks must not be empty")
	}
	return out, nil
}

func (s service) configNetworks() []config.NetworkAttachment {
	var out []config.NetworkAttachment
	for _, a := range s.networks {
		out = append(out, config.NetworkAttachment{Network: a.network, Aliases: a.aliases, IPv4Address: a.ipv4, IPv6Address: a.ipv6, MACAddress: a.mac})
	}
	return out
}

func renderNetworkAttachments(b *strings.Builder, atts []attachment) {
	if len(atts) == 0 {
		return
	}
	b.WriteString("      networks = new Listing {\n")
	for _, a := range atts {
		fmt.Fprintf(b, "        new NetworkAttachment { network = %s", pklString(a.network))
		if len(a.aliases) > 0 {
			b.WriteString("; aliases { ")
			for i, alias := range a.aliases {
				if i > 0 {
					b.WriteString("; ")
				}
				b.WriteString(pklString(alias))
			}
			b.WriteString(" }")
		}
		for _, f := range [][2]string{{"ipv4Address", a.ipv4}, {"ipv6Address", a.ipv6}, {"macAddress", a.mac}} {
			if f[1] != "" {
				fmt.Fprintf(b, "; %s = %s", f[0], pklString(f[1]))
			}
		}
		b.WriteString(" }\n")
	}
	b.WriteString("      }\n")
}

func renderNetworkDeclarations(b *strings.Builder, nets []config.NetworkDeclaration) {
	if len(nets) == 0 {
		return
	}
	b.WriteString("  networks {\n")
	for _, d := range nets {
		fmt.Fprintf(b, "    new Network { name = %s", pklString(d.Name))
		if d.IsExternal() {
			b.WriteString("; ownership = \"external\"")
		}
		if d.Internal {
			b.WriteString("; internal = true")
		}
		if d.EngineName != "" {
			fmt.Fprintf(b, "; engineName = %s", pklString(d.EngineName))
		}
		if d.Driver != "" {
			fmt.Fprintf(b, "; driver = %s", pklString(d.Driver))
		}
		for _, f := range []struct {
			name string
			s    *config.Subnet
		}{{"ipv4", d.IPv4}, {"ipv6", d.IPv6}} {
			if f.s == nil {
				continue
			}
			fmt.Fprintf(b, "; %s { subnet = %s; gateway = %s", f.name, pklString(f.s.Subnet), pklString(f.s.Gateway))
			if f.s.IPRange != "" {
				fmt.Fprintf(b, "; ipRange = %s", pklString(f.s.IPRange))
			}
			b.WriteString(" }")
		}
		b.WriteString(" }\n")
	}
	b.WriteString("  }\n")
}
