package importer

import (
	"fmt"
	"sort"
	"strings"

	"github.com/umayr/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// attachment is a translated service-level network reference.
type attachment struct {
	network string
	aliases []string
}

// parseNetworks translates top-level Compose networks. Only `external: true`
// (optionally with `name:`), and plain bridge networks created by Dill, are
// accepted; ipam, driver_opts, labels, attachable, internal and every other
// key are rejected, as are non-bridge drivers.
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
		d := config.NetworkDeclaration{Name: key.Value, Ownership: config.NetworkManaged}
		if !(v.Kind == yaml.ScalarNode && v.Tag == "!!null") {
			fields, err := mapping(v, "network", "external", "name", "driver")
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
					return nil, problem(f, "invalid external network name")
				}
				if !d.IsExternal() {
					return nil, problem(f, "name is only supported with external: true")
				}
				if name != d.Name {
					d.EngineName = name
				}
			}
			if f := fields["driver"]; f != nil {
				driver, err := literal(f, "network driver")
				if err != nil || driver != "bridge" {
					return nil, problem(f, "only the bridge network driver is supported")
				}
				if d.IsExternal() {
					return nil, problem(f, "external networks must not set a driver")
				}
				d.Driver = driver
			}
		}
		if d.IsExternal() {
			engine := d.Name
			if d.EngineName != "" {
				engine = d.EngineName
			}
			if engineNames[engine] {
				return nil, problem(key, "duplicate external network name")
			}
			engineNames[engine] = true
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// parseServiceNetworks translates a service's `networks:` list or mapping.
// Only `aliases` is supported per network; static addresses, priorities and
// other attachment options are rejected.
func parseServiceNetworks(n *yaml.Node, declared []config.NetworkDeclaration) ([]attachment, error) {
	if n == nil {
		return nil, nil
	}
	known := map[string]bool{}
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
				fields, err := mapping(v, "service network", "aliases")
				if err != nil {
					return nil, err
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
		out = append(out, config.NetworkAttachment{Network: a.network, Aliases: a.aliases})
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
		if d.EngineName != "" {
			fmt.Fprintf(b, "; engineName = %s", pklString(d.EngineName))
		}
		if d.Driver != "" {
			fmt.Fprintf(b, "; driver = %s", pklString(d.Driver))
		}
		b.WriteString(" }\n")
	}
	b.WriteString("  }\n")
}
