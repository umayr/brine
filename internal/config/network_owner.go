package config

import (
	"fmt"
	"slices"
)

// BindNetworkOwners is idempotent; only loader-owned configurations are normalized.
// ValidateRuntime separately refuses unbound programmatic configurations.
func BindNetworkOwners(cfg *DillConfig) error {
	for name, s := range cfg.Services {
		if s == nil || s.NetworkOwner == "" {
			continue
		}
		owner := s.NetworkOwner
		if err := validNamespace(cfg, name, s); err != nil {
			return err
		}
		if !slices.Contains(s.DependsOn, owner) {
			s.DependsOn = append(s.DependsOn, owner)
			if s.Conditions == nil {
				s.Conditions = map[string]DependencyCondition{}
			}
			s.Conditions[owner] = Started
		}
		if s.Policies == nil {
			s.Policies = map[string]DependencyPolicy{}
		}
		s.Policies[owner] = DependencyPolicy{OnReplace: "recreate"}
	}
	return nil
}

// CheckNamespaceSelection refuses operations that would disrupt unselected consumers.
func CheckNamespaceSelection(cfg *DillConfig, names []string) error {
	if cfg == nil || len(names) == 0 {
		return nil
	}
	for n, s := range cfg.Services {
		if s.NetworkOwner != "" && slices.Contains(names, s.NetworkOwner) && !slices.Contains(names, n) {
			return fmt.Errorf("network owner %q has unselected service %q", s.NetworkOwner, n)
		}
	}
	return nil
}

func validNamespace(cfg *DillConfig, name string, s *Service) error {
	owner := s.NetworkOwner
	if cfg.Services[owner] == nil || name == owner || cfg.Services[owner].NetworkOwner != "" {
		return fmt.Errorf("service %q: unknown, self, or nested network owner", name)
	}
	if cfg.Services[owner].NetworkMode != "" || cfg.Services[owner].RequiresPrivilege() || len(cfg.Services[owner].Secrets) != 0 || s.NetworkMode != "" || len(s.Ports) != 0 || s.RequiresPrivilege() || len(s.Secrets) != 0 || s.Hooks != nil || cfg.Services[owner].Hooks != nil {
		return fmt.Errorf("service %q: network sharing conflicts with network mode, port publishing, privilege, secrets or lifecycle hooks", name)
	}
	p := s.Policies[owner]
	if p.Optional || (p.OnReplace != "" && p.OnReplace != "recreate") || s.Conditions[owner] == Completed {
		return fmt.Errorf("service %q: namespace requires a hard, running prerequisite and recreation", name)
	}
	return nil
}
func validateNetworkOwner(cfg *DillConfig, name string, s *Service) error {
	if s.NamespaceID != "" {
		return fmt.Errorf("service %q: runtime namespace ID in desired config", name)
	}
	if s.NetworkOwner == "" {
		return nil
	}
	if err := validNamespace(cfg, name, s); err != nil {
		return err
	}
	if !slices.Contains(s.DependsOn, s.NetworkOwner) || s.Policies[s.NetworkOwner].OnReplace != "recreate" {
		return fmt.Errorf("service %q: unbound network owner", name)
	}
	return nil
}
