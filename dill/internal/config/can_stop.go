package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// CanStopTimeout is how long a canStop job without a timeout may take.
const CanStopTimeout GracePeriod = 30

// ValidName reports whether name can be that of a service or a job.
func ValidName(name string) bool { return len(name) <= 255 && resourceName.MatchString(name) }

// CanStop are the jobs of a service's canStop hook, in the order they are
// asked.
func (c *DillConfig) CanStop(service string) []string {
	if s := c.Services[service]; s != nil && s.Hooks != nil {
		return s.Hooks.CanStop
	}
	return nil
}

// Asked are the jobs that a canStop hook names. Such a job is in no other hook.
func (c *DillConfig) Asked() map[string]bool {
	out := map[string]bool{}
	for name := range c.Services {
		for _, job := range c.CanStop(name) {
			out[job] = true
		}
	}
	return out
}

// CanStopSecrets reports whether asking one of these services runs a job that
// reads a secret.
func (c *DillConfig) CanStopSecrets(services []string) bool {
	return slices.ContainsFunc(services, func(service string) bool {
		return slices.ContainsFunc(c.WithAfterJobs(c.CanStop(service)), func(job string) bool {
			j := c.Jobs[job]
			return j != nil && len(j.Secrets) > 0
		})
	})
}

// validateRunIn holds a job that runs in a service to what an exec can do.
func validateRunIn(cfg *DillConfig, name string, j *Job) error {
	if cfg.Services[j.RunIn] == nil {
		return fmt.Errorf("job %q: runIn names unknown service %q", name, j.RunIn)
	}
	if len(j.Command) == 0 || strings.TrimSpace(j.Command[0]) == "" {
		return fmt.Errorf("job %q requires command", name)
	}
	if j.Timeout != nil && *j.Timeout < 1 {
		return fmt.Errorf("job %q: timeout must be at least 1s", name)
	}
	// Everything else, so that a new field is refused too, less the defaults.
	rest := *j
	rest.RunIn, rest.Command, rest.User, rest.Timeout = "", nil, "", nil
	if rest.PullPolicy == "missing" {
		rest.PullPolicy = ""
	}
	normalizeJobDefaults(map[string]*Job{name: &rest})
	v := reflect.ValueOf(rest)
	for i := range v.NumField() {
		field, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		switch f := v.Field(i); {
		case field == "-" || f.IsZero():
		case (f.Kind() == reflect.Slice || f.Kind() == reflect.Map) && f.Len() == 0:
		default:
			return fmt.Errorf("job %q runs in service %q, so it cannot set %s", name, j.RunIn, field)
		}
	}
	return nil
}

// validateRunInNamed refuses a job with runIn that nothing would ever run.
func validateRunInNamed(cfg *DillConfig) error {
	asked := cfg.Asked()
	for _, name := range slices.Sorted(maps.Keys(cfg.Jobs)) {
		if cfg.Jobs[name].RunIn != "" && !asked[name] {
			return fmt.Errorf("job %q has runIn, so a canStop hook has to name it", name)
		}
	}
	return nil
}
