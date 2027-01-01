package config

import (
	"encoding/json"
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
			return fmt.Errorf("service %q shares the network of %q: choose both", n, s.NetworkOwner)
		}
	}
	return nil
}

func validNamespace(cfg *DillConfig, name string, s *Service) error {
	owner := s.NetworkOwner
	if cfg.Services[owner] == nil || name == owner || cfg.Services[owner].NetworkOwner != "" {
		return fmt.Errorf("service %q: network { service = %q } must name another service that shares no network itself", name, owner)
	}
	if cfg.Services[owner].NetworkMode != "" || cfg.Services[owner].RequiresPrivilege() || s.NetworkMode != "" || len(s.Ports) != 0 || s.RequiresPrivilege() || runsHooks(s) || runsHooks(cfg.Services[owner]) {
		return fmt.Errorf("service %q: the network of %q cannot be shared with ports, privilege or hooks other than canStop, beforeStop and afterStart, or when either has a network of the engine", name, owner)
	}
	p := s.Policies[owner]
	if p.Optional || (p.OnReplace != "" && p.OnReplace != "recreate") || s.Conditions[owner] == Completed {
		return fmt.Errorf("service %q: it shares the network of %q, so its dependsOn entry for it must be required, not \"completed\", and replace it with \"recreate\"", name, owner)
	}
	return nil
}

// runsHooks is whether a service has a hook besides canStop, beforeStop and
// afterStart, which go with a container that is replaced for its network.
func runsHooks(s *Service) bool {
	h := s.Hooks
	return h != nil && len(h.BeforeUp)+len(h.Check)+len(h.AfterUp)+len(h.BeforeDown)+len(h.AfterDown) > 0
}

func validateNetworkOwner(cfg *DillConfig, name string, s *Service) error {
	if s.NamespaceID != "" {
		return fmt.Errorf("service %q: a container ID is not part of a recipe", name)
	}
	if s.NetworkOwner == "" {
		return nil
	}
	if err := validNamespace(cfg, name, s); err != nil {
		return err
	}
	if !slices.Contains(s.DependsOn, s.NetworkOwner) || s.Policies[s.NetworkOwner].OnReplace != "recreate" {
		return fmt.Errorf("service %q: its network is not bound to the other service", name)
	}
	return nil
}

// decodeNetworkKey reads the recipe's `network` of each service, a mode of the
// engine or {"service": name}, into the NetworkMode or NetworkOwner that the
// strict decoder expects. Those two are no names of a recipe.
func decodeNetworkKey(raw json.RawMessage) (json.RawMessage, error) {
	var obj, services map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if obj["services"] == nil {
		return raw, nil
	}
	if err := json.Unmarshal(obj["services"], &services); err != nil {
		return nil, err
	}
	changed := false
	for _, name := range sortedJSONKeys(services) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(services[name], &fields); err != nil {
			return nil, err
		}
		path := fmt.Sprintf("services[%q]", name)
		for _, key := range []string{"networkMode", "networkOwner"} {
			if _, ok := fields[key]; ok {
				return nil, fmt.Errorf("%s: unknown property %q", path, key)
			}
		}
		network, ok := fields["network"]
		if !ok {
			continue
		}
		delete(fields, "network")
		changed = true
		var value any
		if err := json.Unmarshal(network, &value); err != nil {
			return nil, fmt.Errorf("%s.network: %w", path, err)
		}
		switch value := value.(type) {
		case nil:
		case string:
			if value == "" {
				return nil, fmt.Errorf("%s.network: must not be empty", path)
			}
			fields["networkMode"] = network
		default:
			var of struct {
				Service string `json:"service"`
			}
			if err := decodeStrictAt(network, &of, path+".network"); err != nil {
				return nil, err
			}
			if of.Service == "" {
				return nil, fmt.Errorf("%s.network: names no service", path)
			}
			fields["networkOwner"], _ = json.Marshal(of.Service)
		}
		services[name], _ = json.Marshal(fields)
	}
	if !changed {
		return raw, nil
	}
	obj["services"], _ = json.Marshal(services)
	return json.Marshal(obj)
}
