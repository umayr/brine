package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// validateDecodedShape checks requirements that Go's zero values otherwise erase
// when a module supplies its own JSON instead of amending dill.pkl.
func validateDecodedShape(raw json.RawMessage, cfg *DillConfig) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("parsing pkl output: %w", err)
	}
	required := func(m map[string]json.RawMessage, key, path string) error {
		v, ok := m[key]
		if !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return fmt.Errorf("%s: required value is missing or null", strings.TrimPrefix(path+"."+key, "."))
		}
		return nil
	}
	if err := required(obj, "services", ""); err != nil {
		return err
	}
	if v, ok := obj["engine"]; ok && string(v) != "null" && cfg.Engine != "docker" && cfg.Engine != "podman" {
		return fmt.Errorf("engine: invalid engine %q", cfg.Engine)
	}
	if v, ok := obj["secrets"]; ok {
		var items []json.RawMessage
		if err := json.Unmarshal(v, &items); err != nil {
			return ErrSecretUnavailable
		}
		for _, item := range items {
			if err := requireJSONFields(item, "name"); err != nil {
				return ErrSecretUnavailable
			}
		}
	}
	var services map[string]json.RawMessage
	if err := json.Unmarshal(obj["services"], &services); err != nil {
		return fmt.Errorf("services: %w", err)
	}
	for _, name := range sortedJSONKeys(services) {
		rawService := services[name]
		path := fmt.Sprintf("services[%q]", name)
		if bytes.Equal(bytes.TrimSpace(rawService), []byte("null")) {
			return fmt.Errorf("%s: service must not be null", path)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rawService, &fields); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := required(fields, "image", path); err != nil {
			return err
		}
		svc := cfg.Services[name]
		if v, ok := fields["secrets"]; ok {
			if err := validateGrantShape(v, svc.Secrets); err != nil {
				return err
			}
		}
		if svc.Image == "" {
			return fmt.Errorf("%s.image: must not be empty", path)
		}
		if _, ok := fields["restart"]; ok && svc.Restart != "no" && svc.Restart != "always" && svc.Restart != "on-failure" && svc.Restart != "unless-stopped" {
			return fmt.Errorf("%s.restart: invalid value %q", path, svc.Restart)
		}
		if _, ok := fields["pullPolicy"]; ok && svc.PullPolicy != "always" && svc.PullPolicy != "missing" && svc.PullPolicy != "never" {
			return fmt.Errorf("%s.pullPolicy: invalid value %q", path, svc.PullPolicy)
		}
		if v, ok := fields["healthcheck"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			var hc map[string]json.RawMessage
			if err := json.Unmarshal(v, &hc); err != nil {
				return fmt.Errorf("%s.healthcheck: %w", path, err)
			}
			if err := required(hc, "test", path+".healthcheck"); err != nil {
				return err
			}
		}
	}
	for _, name := range cfg.SnapshotServices() {
		var service struct {
			Snapshot struct {
				Secrets json.RawMessage `json:"secrets"`
			} `json:"snapshot"`
		}
		var services map[string]json.RawMessage
		if err := json.Unmarshal(obj["services"], &services); err != nil {
			return fmt.Errorf("services: %w", err)
		}
		if err := json.Unmarshal(services[name], &service); err != nil {
			return fmt.Errorf("services[%q]: %w", name, err)
		}
		if raw := service.Snapshot.Secrets; raw != nil {
			if err := validateGrantShape(raw, cfg.Services[name].Snapshot.Secrets); err != nil {
				return err
			}
		}
	}
	if len(cfg.Jobs) == 0 {
		return nil
	}
	var jobs map[string]struct {
		Secrets json.RawMessage `json:"secrets"`
	}
	if err := json.Unmarshal(obj["jobs"], &jobs); err != nil {
		return fmt.Errorf("jobs: %w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		if job := cfg.Jobs[name]; job != nil && jobs[name].Secrets != nil {
			if err := validateGrantShape(jobs[name].Secrets, job.Secrets); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateGrantShape requires each grant's name and target, and gives an
// omitted mode its default.
func validateGrantShape(raw json.RawMessage, grants []SecretGrant) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return ErrSecretUnavailable
	}
	for i, item := range items {
		if err := requireJSONFields(item, "name", "target"); err != nil {
			return ErrSecretUnavailable
		}
		var grant map[string]json.RawMessage
		if err := json.Unmarshal(item, &grant); err != nil {
			return ErrSecretUnavailable
		}
		if _, ok := grant["mode"]; !ok {
			grants[i].Mode = 256
		}
	}
	return nil
}
