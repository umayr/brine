package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// SystemLabelPrefix reserves Dill-owned labels, including ownership and
// provenance annotations, against service-label overrides.
const SystemLabelPrefix = "dill."

// ValidateRuntime checks invariants that Pkl's type system cannot express.
// These checks protect Dill's system labels and catch shorthand values that
// are parsed after Pkl evaluation.
func ValidateRuntime(cfg *DillConfig) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	for _, w := range cfg.StorageWorkloads() {
		if svc := w.Workload; svc != nil && !reflect.DeepEqual(cfg.Volumes, svc.DeclaredVolumes) && (len(cfg.Volumes) != 0 || len(svc.DeclaredVolumes) != 0) {
			return fmt.Errorf("unbound volume declarations")
		}
	}
	if err := validateNetworks(cfg); err != nil {
		return err
	}
	if err := validateLifecycle(cfg); err != nil {
		return err
	}
	if err := ValidateSecrets(cfg); err != nil {
		return err
	}
	containerNames := make(map[string]string)
	names := make([]string, 0, len(cfg.Services))
	for name := range cfg.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		svc := cfg.Services[name]
		if svc == nil {
			return fmt.Errorf("service %q is nil", name)
		}
		if err := validateNetworkOwner(cfg, name, svc); err != nil {
			return err
		}
		for dep, cond := range svc.Conditions {
			d := cfg.Services[dep]
			if d == nil {
				if svc.Policies[dep].Optional {
					continue
				}
				return fmt.Errorf("dependency %q not found", dep)
			}
			switch cond {
			case Healthy:
				// Without a declared check the image must define one. Only the
				// deployment can see that; it verifies before changing anything.
				if d.HealthCheck != nil && !d.HasHealthCheck() {
					return fmt.Errorf("healthy dependency %q requires an enabled healthcheck", dep)
				}
			case Completed:
				if d.Restart != "" && d.Restart != "no" {
					return fmt.Errorf("completion dependency %q requires restart=no", dep)
				}
			case Started:
			default:
				return fmt.Errorf("invalid dependency condition")
			}
		}
		switch svc.NetworkMode {
		case "", "bridge", "host", "none":
		default:
			return fmt.Errorf("service %q: networkMode must be bridge, host or none (use networks or networkOwner otherwise)", name)
		}
		if err := distinctNames(svc.DependsOn); err != nil {
			return fmt.Errorf("service %q dependsOn: %w", name, err)
		}
		if svc.Entrypoint != nil && (len(svc.Entrypoint) == 0 || svc.Entrypoint[0] == "") {
			return fmt.Errorf("service %q: entrypoint requires a non-empty executable", name)
		}
		for _, arg := range svc.Entrypoint {
			if strings.IndexByte(arg, 0) >= 0 {
				return fmt.Errorf("service %q: invalid entrypoint argument", name)
			}
		}
		if svc.ContainerName != "" {
			if previous, exists := containerNames[svc.ContainerName]; exists {
				return fmt.Errorf("service %q containerName %q duplicates service %q", name, svc.ContainerName, previous)
			}
			containerNames[svc.ContainerName] = name
		}
		for label := range svc.Labels {
			if strings.HasPrefix(label, SystemLabelPrefix) {
				return fmt.Errorf("service %q label %q uses reserved prefix %q", name, label, SystemLabelPrefix)
			}
		}
		if _, err := NormalizePorts(svc.Ports); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if _, err := svc.NormalizedVolumes(); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if _, err := NormalizeResources(svc); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if err := ValidateServiceFields(svc); err != nil {
			return fmt.Errorf("service %q: %w", name, err)
		}
		if svc.HealthCheck != nil {
			if svc.HealthCheck.Retries != nil && *svc.HealthCheck.Retries < 1 {
				return fmt.Errorf("service %q healthcheck retries: must be at least 1", name)
			}
			for _, field := range []struct {
				name string
				raw  *json.RawMessage
			}{
				{"interval", svc.HealthCheck.Interval}, {"timeout", svc.HealthCheck.Timeout}, {"startPeriod", svc.HealthCheck.StartPeriod},
			} {
				d, err := ParsePklDuration(field.raw)
				if err != nil {
					return fmt.Errorf("service %q healthcheck %s: %w", name, field.name, err)
				}
				if field.raw != nil && d < time.Millisecond {
					return fmt.Errorf("service %q healthcheck %s: must be at least 1ms", name, field.name)
				}
			}
			if _, err := NormalizeHealthCheckTest(svc.HealthCheck.Test); err != nil {
				return fmt.Errorf("service %q: %w", name, err)
			}
		}
	}
	if err := ValidateGraph(cfg.Services); err != nil {
		return err
	}
	return validatePublishedPorts(cfg.Services)
}

// EffectiveContainerName returns the engine name after applying the stack override.
// Callers without an explicit service definition use the same default.
func (svc *Service) EffectiveContainerName(stack, service string) string {
	if svc != nil && svc.ContainerName != "" {
		return svc.ContainerName
	}
	return stack + "_" + service
}

// ValidateNames refuses two containers, volumes or networks that have the same
// name on the engine, once the stack's own name is settled.
func ValidateNames(cfg *DillConfig, stack string) error {
	used := map[string]string{}
	for _, name := range sortedNames(cfg.Services) {
		svc := cfg.Services[name]
		if svc == nil {
			return fmt.Errorf("service %q is nil", name)
		}
		container := svc.EffectiveContainerName(stack, name)
		if previous, exists := used[container]; exists {
			return fmt.Errorf("service %q containerName %q conflicts with service %q", name, container, previous)
		}
		used[container] = name
	}
	used = map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Volumes)) {
		d := cfg.Volumes[name]
		engine := VolumeMount{Type: "volume", Source: name, Name: d.Name, External: d.Ownership == VolumeExternal}.EngineName(stack)
		if previous, exists := used[engine]; exists {
			return fmt.Errorf("volume %q: engine name %q duplicates volume %q", name, engine, previous)
		}
		used[engine] = name
	}
	used = map[string]string{}
	for _, d := range cfg.Networks {
		engine := d.engineNameIn(stack)
		if previous, exists := used[engine]; exists {
			return fmt.Errorf("network %q: engine name %q duplicates network %q", d.Name, engine, previous)
		}
		used[engine] = d.Name
	}
	return nil
}

// ValidateGraph checks the entire declared dependency graph before target access.
// networkMode remains engine-native; managed namespace edges are deferred to #9.
func ValidateGraph(services map[string]*Service) error {
	_, err := DependencyOrder(services)
	return err
}

// DependencyOrder validates the whole graph and returns services prerequisite-first.
func DependencyOrder(services map[string]*Service) ([]string, error) {
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	order := make([]string, 0, len(names))
	state := make(map[string]uint8, len(names))
	var visit func(string) error
	visit = func(name string) error {
		if state[name] == 2 {
			return nil
		}
		svc := services[name]
		if svc == nil {
			return fmt.Errorf("service %q is nil", name)
		}
		state[name] = 1
		for i, dep := range svc.DependsOn {
			if _, ok := services[dep]; !ok {
				if svc.Policies[dep].Optional {
					continue
				}
				return fmt.Errorf("service %q dependsOn[%d]: %q is not defined", name, i, dep)
			}
			if state[dep] == 1 {
				return fmt.Errorf("cycle detected involving service %q: service %q dependsOn[%d] references %q", dep, name, i, dep)
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[name] = 2
		order = append(order, name)
		return nil
	}
	for _, name := range names {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return order, nil
}
