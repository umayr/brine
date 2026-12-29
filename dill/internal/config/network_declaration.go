package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// NetworkDeclaration mirrors the Pkl Network class. Managed networks are
// created by Dill and carry its ownership labels; external
// networks must already exist and are never created, modified or deleted.
type NetworkDeclaration struct {
	Name       string `json:"name"`
	Ownership  string `json:"ownership"`
	EngineName string `json:"engineName,omitempty"`
	Driver     string `json:"driver,omitempty"`
	Internal   bool   `json:"internal,omitempty"`
	// Parent and Mode are of macvlan and ipvlan.
	Parent string  `json:"parent,omitempty"`
	Mode   string  `json:"mode,omitempty"`
	IPv4   *Subnet `json:"ipv4,omitempty"`
	IPv6   *Subnet `json:"ipv6,omitempty"`
}

// IsExternal reports whether the network must pre-exist and is never touched by Dill.
func (d NetworkDeclaration) IsExternal() bool { return d.Ownership == NetworkExternal }

const (
	NetworkManaged  = "managed"
	NetworkExternal = "external"

	// DefaultNetwork is the reserved attachment name of the implicit per-stack
	// network (engine name: the stack). It needs no declaration.
	DefaultNetwork = "default"
)

// NetworkAttachment mirrors the Pkl NetworkAttachment class.
type NetworkAttachment struct {
	Network     string   `json:"network"`
	Aliases     []string `json:"aliases"`
	IPv4Address string   `json:"ipv4Address,omitempty"`
	IPv6Address string   `json:"ipv6Address,omitempty"`
	MACAddress  string   `json:"macAddress,omitempty"`
}

// ResolvedNetwork is one declared attachment with engine-facing names.
type ResolvedNetwork struct {
	Declared   string // declaration name
	EngineName string // exact engine network name
	External   bool
	// Implicit marks the per-stack network, which needs no declaration.
	Implicit bool
	// Internal is the declared internal flag of a managed network.
	Internal bool
	// Aliases are the DNS aliases to request, including the implicit service
	// name on managed networks. Sorted and unique.
	Aliases []string
	// Settings is nil for an external network and for a plain bridge.
	Settings *NetworkSettings
	// The fixed addresses of this attachment, or empty.
	IPv4Address, IPv6Address, MACAddress string
}

var networkID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ManagedNetworkName is the engine name of a managed declared network.
func ManagedNetworkName(stack, declared string) string { return stack + "_" + declared }

// BindNetworks validates declarations and attachments and binds the
// declarations to each service and job, mirroring BindVolumes. It is idempotent.
func BindNetworks(cfg *DillConfig) error {
	if err := validateNetworkDeclarations(cfg.Networks); err != nil {
		return err
	}
	decls := make(map[string]NetworkDeclaration, len(cfg.Networks))
	for _, d := range cfg.Networks {
		decls[d.Name] = d
	}
	for name, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		if len(decls) == 0 {
			svc.DeclaredNetworks = nil
		} else {
			svc.DeclaredNetworks = decls
		}
		if err := validateAttachments(serviceNamed(name), svc, decls); err != nil {
			return err
		}
	}
	for name, job := range cfg.Jobs {
		if job == nil {
			continue
		}
		if len(decls) == 0 {
			job.DeclaredNetworks = nil
		} else {
			job.DeclaredNetworks = decls
		}
		if err := validateAttachments(jobNamed(name), job.Workload(), decls); err != nil {
			return err
		}
	}
	return validateFixedAddresses(cfg, decls)
}

// serviceNamed and jobNamed are how a refusal names whose setting it is.
func serviceNamed(name string) string { return fmt.Sprintf("service %q", name) }
func jobNamed(name string) string     { return fmt.Sprintf("job %q", name) }

func sortedNames(services map[string]*Service) []string {
	return slices.Sorted(maps.Keys(services))
}

func validateNetworkDeclarations(nets []NetworkDeclaration) error {
	seen := map[string]bool{}
	engine := map[string]string{}
	for i, d := range nets {
		if d.Name == "" || !networkID.MatchString(d.Name) {
			return fmt.Errorf("network %q: invalid name", d.Name)
		}
		if d.Name == DefaultNetwork {
			return fmt.Errorf("network %q is the stack's own: attach to it with networks { [%q] {} } and do not declare it", d.Name, d.Name)
		}
		if seen[d.Name] {
			return fmt.Errorf("network %q is declared twice", d.Name)
		}
		seen[d.Name] = true
		if d.Ownership != NetworkManaged && d.Ownership != NetworkExternal {
			return fmt.Errorf("network %q: invalid ownership %q (want managed or external)", d.Name, d.Ownership)
		}
		if d.EngineName != "" && !networkID.MatchString(d.EngineName) {
			return fmt.Errorf("network %q: invalid engineName %q", d.Name, d.EngineName)
		}
		if d.IsExternal() {
			if d.Driver != "" {
				return fmt.Errorf("network %q: external networks are not created by Dill and must not set a driver", d.Name)
			}
			if d.Internal {
				return fmt.Errorf("network %q: internal is only valid for managed networks; an external network is never modified", d.Name)
			}
			switch en := d.engineNameOrName(); en {
			case "bridge", "host", "none", "default":
				return fmt.Errorf("network %q: %q is a built-in engine network; declare a user-defined bridge network instead", d.Name, en)
			}
		} else if d.EngineName != "" {
			switch d.EngineName {
			case "bridge", "host", "none", "default":
				return fmt.Errorf("network %q: engineName %q is a built-in engine network; choose another name", d.Name, d.EngineName)
			}
		}
		if err := validateAddressing(&nets[i]); err != nil {
			return err
		}
		// A default managed name holds the stack's: see ValidateNames.
		if d.EngineName != "" || d.IsExternal() {
			key := d.engineNameOrName()
			if prior, ok := engine[key]; ok {
				return fmt.Errorf("network %q: engine name %q duplicates network %q", d.Name, key, prior)
			}
			engine[key] = d.Name
		}
	}
	return validateSubnetOverlap(nets)
}

// engineNameIn is the network's name on the engine, in the stack.
func (d NetworkDeclaration) engineNameIn(stack string) string {
	if d.IsExternal() || d.EngineName != "" {
		return d.engineNameOrName()
	}
	return ManagedNetworkName(stack, d.Name)
}

func (d NetworkDeclaration) engineNameOrName() string {
	if d.EngineName != "" {
		return d.EngineName
	}
	return d.Name
}

func validateAttachments(who string, svc *Service, decls map[string]NetworkDeclaration) error {
	switch svc.NetworkMode {
	case "host", "none":
		if len(svc.Ports) > 0 {
			return fmt.Errorf("%s: ports cannot be published with network = %q (the engine ignores them)", who, svc.NetworkMode)
		}
	}
	if len(svc.Networks) == 0 {
		return nil
	}
	if svc.NetworkMode != "" || svc.NetworkOwner != "" {
		return fmt.Errorf("%s: networks cannot be combined with network", who)
	}
	seen := map[string]bool{}
	for _, a := range svc.Networks {
		if _, ok := decls[a.Network]; !ok && a.Network != DefaultNetwork {
			return fmt.Errorf("%s: unknown network %q (declare it in networks)", who, a.Network)
		}
		if seen[a.Network] {
			return fmt.Errorf("%s: attaches to network %q twice", who, a.Network)
		}
		seen[a.Network] = true
		aliases := map[string]bool{}
		for _, alias := range a.Aliases {
			if !networkID.MatchString(alias) {
				return fmt.Errorf("%s network %q: invalid alias %q", who, a.Network, alias)
			}
			if aliases[alias] {
				return fmt.Errorf("%s network %q: duplicate alias %q", who, a.Network, alias)
			}
			aliases[alias] = true
		}
	}
	return nil
}

// validateNetworks is the ValidateRuntime check; it also refuses a
// configuration whose declarations were not bound to its services.
func validateNetworks(cfg *DillConfig) error {
	if err := validateNetworkDeclarations(cfg.Networks); err != nil {
		return err
	}
	decls := make(map[string]NetworkDeclaration, len(cfg.Networks))
	for _, d := range cfg.Networks {
		decls[d.Name] = d
	}
	names := sortedNames(cfg.Services)
	for _, name := range names {
		svc := cfg.Services[name]
		if svc == nil {
			continue
		}
		if err := validateAttachments(serviceNamed(name), svc, decls); err != nil {
			return err
		}
		if len(svc.Networks) > 0 && len(svc.DeclaredNetworks) != len(decls) {
			return fmt.Errorf("unbound network declarations")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		job := cfg.Jobs[name]
		if job == nil {
			continue // refused by validateJob
		}
		if err := validateAttachments(jobNamed(name), job.Workload(), decls); err != nil {
			return err
		}
		if len(job.Networks) > 0 && len(job.DeclaredNetworks) != len(decls) {
			return fmt.Errorf("unbound network declarations")
		}
	}
	return validateFixedAddresses(cfg, decls)
}

// ResolveNetworks returns the service's attachments with engine names, sorted
// by engine name. It returns nil for a legacy service without attachments,
// which joins the implicit stack network. Managed networks also resolve the
// service name, if there is one; external networks resolve only the declared
// aliases.
func (s *Service) ResolveNetworks(stack, service string) ([]ResolvedNetwork, error) {
	if len(s.Networks) == 0 {
		return nil, nil
	}
	out := make([]ResolvedNetwork, 0, len(s.Networks))
	for _, a := range s.Networks {
		d, ok := s.DeclaredNetworks[a.Network]
		if a.Network == DefaultNetwork {
			d, ok = NetworkDeclaration{Name: DefaultNetwork, Ownership: NetworkManaged}, true
		}
		if !ok {
			return nil, fmt.Errorf("service %q: unknown network %q", service, a.Network)
		}
		r := ResolvedNetwork{Declared: d.Name, External: d.IsExternal(), Internal: d.Internal, Settings: d.Settings(),
			IPv4Address: a.IPv4Address, IPv6Address: a.IPv6Address, MACAddress: a.MACAddress}
		if a.Network == DefaultNetwork {
			r.Implicit = true
			r.EngineName = stack
		} else {
			r.EngineName = d.engineNameIn(stack)
		}
		set := map[string]bool{}
		for _, alias := range a.Aliases {
			set[alias] = true
		}
		if !d.IsExternal() && service != "" {
			set[service] = true
		}
		for alias := range set {
			r.Aliases = append(r.Aliases, alias)
		}
		sort.Strings(r.Aliases)
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b ResolvedNetwork) int { return strings.Compare(a.EngineName, b.EngineName) })
	return out, nil
}

// OnStackNetwork reports whether the workload joins the network named after the
// stack.
func (s *Service) OnStackNetwork() bool {
	if len(s.Networks) == 0 {
		return s.NetworkMode == "" && s.NetworkOwner == ""
	}
	return slices.ContainsFunc(s.Networks, func(a NetworkAttachment) bool { return a.Network == DefaultNetwork })
}

// UsesStackNetwork reports whether anything of the recipe joins the network
// named after the stack: a service, a job or a snapshot's commands.
func (c *DillConfig) UsesStackNetwork() bool {
	return slices.ContainsFunc(c.StorageWorkloads(), func(w StorageWorkload) bool { return w.Workload != nil && w.Workload.OnStackNetwork() })
}

// ExplicitAliases returns the aliases a user must declare to be visible in the
// plan, i.e. Aliases without the implicit service name on managed networks.
func (r ResolvedNetwork) ExplicitAliases(service string) []string {
	var out []string
	for _, a := range r.Aliases {
		if !r.External && a == service {
			continue
		}
		out = append(out, a)
	}
	return out
}
