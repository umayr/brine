package config

import (
	"encoding/json"
	"fmt"
)

// DependencyCondition mirrors the Pkl string-literal union. The Pkl condition
// "ready" is stored as the empty condition: wait for healthy when the service has
// an enabled healthcheck, otherwise for started.
type DependencyCondition string

const (
	Started   DependencyCondition = "started"
	Healthy   DependencyCondition = "healthy"
	Completed DependencyCondition = "completed"

	// readyCondition is the Pkl spelling of the empty condition.
	readyCondition = "ready"
)

type DependencyPolicy struct {
	Optional  bool
	OnReplace string
}
type dependencyMetadata struct {
	conditions map[string]DependencyCondition
	policies   map[string]DependencyPolicy
}
type dependency struct {
	Required  *bool               `json:"required,omitempty"`
	OnReplace string              `json:"onReplace,omitempty"`
	Service   string              `json:"service"`
	Condition DependencyCondition `json:"condition"`
}

// decodeDependencies validates the service dependsOn Dependency objects and
// replaces them by the plain service-name list the strict decoder expects. The
// conditions and policies are returned separately. Job dependencies and all
// unrelated fields keep their existing validation.
func decodeDependencies(raw json.RawMessage) (json.RawMessage, map[string]dependencyMetadata, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, nil, err
	}
	var services map[string]json.RawMessage
	if v := obj["services"]; v == nil {
		return raw, nil, nil
	} else if err := json.Unmarshal(v, &services); err != nil {
		return nil, nil, err
	}
	out := map[string]dependencyMetadata{}
	changed := false
	for name, v := range services {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(v, &fields); err != nil {
			return nil, nil, err
		}
		deps := fields["dependsOn"]
		if deps == nil || string(deps) == "null" {
			continue
		}
		var items []json.RawMessage
		if err := json.Unmarshal(deps, &items); err != nil {
			return nil, nil, err
		}
		names := make([]string, 0, len(items))
		conditions := map[string]DependencyCondition{}
		var policies map[string]DependencyPolicy
		seen := map[string]bool{}
		for _, item := range items {
			if err := requireJSONFields(item, "service", "condition"); err != nil {
				return nil, nil, fmt.Errorf("service %q dependsOn: invalid Dependency object: %w", name, err)
			}
			var d dependency
			if err := decodeStrictAt(item, &d, "dependsOn"); err != nil {
				return nil, nil, fmt.Errorf("service %q dependsOn: invalid Dependency object: %w", name, err)
			}
			if len(d.Service) > 255 || !resourceName.MatchString(d.Service) || seen[d.Service] {
				return nil, nil, fmt.Errorf("empty, invalid or duplicate dependency for %q", name)
			}
			seen[d.Service] = true
			switch string(d.Condition) {
			case readyCondition:
			case string(Started), string(Healthy), string(Completed):
				conditions[d.Service] = d.Condition
			default:
				return nil, nil, fmt.Errorf("invalid dependency condition for %q", name)
			}
			switch d.OnReplace {
			case "", "none":
				d.OnReplace = ""
			case "restart", "recreate":
			default:
				return nil, nil, fmt.Errorf("invalid dependency replacement policy for %q", name)
			}
			if (d.Required != nil && !*d.Required) || d.OnReplace != "" {
				if policies == nil {
					policies = map[string]DependencyPolicy{}
				}
				policies[d.Service] = DependencyPolicy{Optional: d.Required != nil && !*d.Required, OnReplace: d.OnReplace}
			}
			names = append(names, d.Service)
		}
		fields["dependsOn"], _ = json.Marshal(names)
		services[name], _ = json.Marshal(fields)
		changed = true
		if len(conditions) != 0 || len(policies) != 0 {
			out[name] = dependencyMetadata{conditions, policies}
		}
	}
	if !changed {
		return raw, nil, nil
	}
	obj["services"], _ = json.Marshal(services)
	b, err := json.Marshal(obj)
	return b, out, err
}

// MarshalJSON renders dependsOn as Dependency objects in the effective config
// shown to operators.
func (s Service) MarshalJSON() ([]byte, error) {
	type plain Service
	if len(s.DependsOn) == 0 {
		return json.Marshal(plain(s))
	}
	items := make([]dependency, 0, len(s.DependsOn))
	for _, n := range s.DependsOn {
		c := s.Conditions[n]
		if c == "" {
			c = readyCondition
		}
		d := dependency{Service: n, Condition: c, OnReplace: s.Policies[n].OnReplace}
		if s.Policies[n].Optional {
			v := false
			d.Required = &v
		}
		items = append(items, d)
	}
	return json.Marshal(struct {
		plain
		Depends []dependency `json:"dependsOn"`
	}{plain(s), items})
}
