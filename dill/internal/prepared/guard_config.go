package prepared

import "github.com/umayr/brine/dill/internal/config"

// GuardConfig supplies only the subset required by the existing Docker guards.
// It reconstructs no source, invokes no loader or planner, and carries no
// overrides. A caller must execute the saved actions rather than plan this config.
func (u BoundUpdate) GuardConfig() (*config.DillConfig, error) {
	if !u.valid() || u.Target.Engine != "docker" {
		return nil, ErrEvidence
	}
	cfg := &config.DillConfig{Name: u.Stack, Engine: "docker", Services: make(map[string]*config.Service, len(u.Replacements))}
	for _, replacement := range u.Replacements {
		cfg.Services[replacement.Service] = &config.Service{Image: replacement.Image, PullPolicy: "never", Restart: "no"}
	}
	return cfg, nil
}
