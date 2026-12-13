package config

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// NetworkDeclaration mirrors the Pkl Network class. Managed networks are
// created by Dill (bridge only) and carry its ownership labels; external
// networks must already exist and are never created, modified or deleted.
type NetworkDeclaration struct {
	Name       string `json:"name"`
	Ownership  string `json:"ownership"`
	EngineName string `json:"engineName,omitempty"`
	Driver     string `json:"driver,omitempty"`
}

// IsExternal reports whether the network must pre-exist and is never touched by Dill.
func (d NetworkDeclaration) IsExternal() bool { return d.Ownership == NetworkExternal }

const (
	NetworkManaged  = "managed"
	NetworkExternal = "external"
)

// NetworkAttachment mirrors the Pkl NetworkAttachment class.
type NetworkAttachment struct {
	Network string   `json:"network"`
	Aliases []string `json:"aliases"`
}

// ResolvedNetwork is one declared attachment with engine-facing names.
type ResolvedNetwork struct {
	Declared   string // declaration name
	EngineName string // exact engine network name
	External   bool
	// Aliases are the DNS aliases to request, including the implicit service
	// name on managed networks. Sorted and unique.
	Aliases []string
}

var networkID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ManagedNetworkName is the engine name of a managed declared network.
func ManagedNetworkName(stack, declared string) string { return stack + "_" + declared }

// BindNetworks validates declarations and attachments and binds the
// declarations to each service, mirroring BindVolumes. It is idempotent.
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
		if err := validateAttachments(name, svc, decls); err != nil {
			return err
		}
	}
	return nil
}

func validateNetworkDeclarations(nets []NetworkDeclaration) error {
	seen := map[string]bool{}
	engine := map[string]string{}
	for i, d := range nets {
		if d.Name == "" || !networkID.MatchString(d.Name) {
			return fmt.Errorf("networks[%d]: invalid network name %q", i, d.Name)
		}
		if seen[d.Name] {
			return fmt.Errorf("networks[%d]: duplicate network declaration %q", i, d.Name)
		}
		seen[d.Name] = true
		if d.Ownership != NetworkManaged && d.Ownership != NetworkExternal {
			return fmt.Errorf("network %q: invalid ownership %q (want managed or external)", d.Name, d.Ownership)
		}
		if d.Driver != "" && d.Driver != "bridge" {
			return fmt.Errorf("network %q: unsupported driver %q (only the bridge driver is supported)", d.Name, d.Driver)
		}
		if d.IsExternal() {
			if d.Driver != "" {
				return fmt.Errorf("network %q: external networks are not created by Dill and must not set a driver", d.Name)
			}
			if d.EngineName != "" && !networkID.MatchString(d.EngineName) {
				return fmt.Errorf("network %q: invalid engineName %q", d.Name, d.EngineName)
			}
			switch en := d.engineNameOrName(); en {
			case "bridge", "host", "none", "default":
				return fmt.Errorf("network %q: %q is a built-in engine network; declare a user-defined bridge network instead", d.Name, en)
			}
		} else if d.EngineName != "" {
			return fmt.Errorf("network %q: engineName is only valid for external networks", d.Name)
		}
		key := d.engineNameOrName()
		if d.IsExternal() {
			if prior, ok := engine[key]; ok {
				return fmt.Errorf("network %q: external engine name %q duplicates network %q", d.Name, key, prior)
			}
			engine[key] = d.Name
		}
	}
	return nil
}

func (d NetworkDeclaration) engineNameOrName() string {
	if d.EngineName != "" {
		return d.EngineName
	}
	return d.Name
}

func validateAttachments(service string, svc *Service, decls map[string]NetworkDeclaration) error {
	if len(svc.Networks) == 0 {
		return nil
	}
	if svc.NetworkMode != "" || svc.NetworkOwner != "" {
		return fmt.Errorf("service %q: networks cannot be combined with networkMode or networkOwner", service)
	}
	seen := map[string]bool{}
	for i, a := range svc.Networks {
		if _, ok := decls[a.Network]; !ok {
			return fmt.Errorf("service %q networks[%d]: unknown network %q (declare it in config.networks)", service, i, a.Network)
		}
		if seen[a.Network] {
			return fmt.Errorf("service %q networks[%d]: duplicate attachment to network %q", service, i, a.Network)
		}
		seen[a.Network] = true
		aliases := map[string]bool{}
		for _, alias := range a.Aliases {
			if !networkID.MatchString(alias) {
				return fmt.Errorf("service %q network %q: invalid alias %q", service, a.Network, alias)
			}
			if aliases[alias] {
				return fmt.Errorf("service %q network %q: duplicate alias %q", service, a.Network, alias)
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
	names := make([]string, 0, len(cfg.Services))
	for n := range cfg.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		svc := cfg.Services[name]
		if svc == nil {
			continue
		}
		if err := validateAttachments(name, svc, decls); err != nil {
			return err
		}
		if len(svc.Networks) > 0 && len(svc.DeclaredNetworks) != len(decls) {
			return fmt.Errorf("unbound network declarations")
		}
	}
	return nil
}

// ResolveNetworks returns the service's attachments with engine names, sorted
// by engine name. It returns nil for a legacy service without attachments,
// which joins the implicit stack network. Managed networks also resolve the
// service name; external networks resolve only the declared aliases.
func (s *Service) ResolveNetworks(stack, service string) ([]ResolvedNetwork, error) {
	if len(s.Networks) == 0 {
		return nil, nil
	}
	out := make([]ResolvedNetwork, 0, len(s.Networks))
	for _, a := range s.Networks {
		d, ok := s.DeclaredNetworks[a.Network]
		if !ok {
			return nil, fmt.Errorf("service %q: unknown network %q", service, a.Network)
		}
		r := ResolvedNetwork{Declared: d.Name, External: d.IsExternal()}
		if d.IsExternal() {
			r.EngineName = d.engineNameOrName()
		} else {
			r.EngineName = ManagedNetworkName(stack, d.Name)
		}
		set := map[string]bool{}
		for _, alias := range a.Aliases {
			set[alias] = true
		}
		if !d.IsExternal() {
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
