package config

import "testing"

// Pkl refuses most of these before Dill sees them. A caller that builds its own
// configuration is told the same.
func TestLifecycleRefusals(t *testing.T) {
	t.Parallel()
	job := func(change func(*Job)) *DillConfig {
		j := &Job{Image: "tool", Command: []string{"true"}}
		change(j)
		return &DillConfig{Jobs: map[string]*Job{"a": j}, Services: map[string]*Service{"web": {Image: "web"}}}
	}
	hooks := func(h LifecycleHooks) *DillConfig {
		return &DillConfig{
			Jobs: map[string]*Job{"a": {Image: "tool", Command: []string{"true"}, DependsOn: []string{"db"}},
				"hand": {Image: "tool", Command: []string{"true"}, Trigger: "manual"}},
			Services: map[string]*Service{"web": {Image: "web", Hooks: &h}, "db": {Image: "db"}},
		}
	}
	short := GracePeriod(0)
	for want, cfg := range map[string]*DillConfig{
		`job "a" is nil`:                                                               {Jobs: map[string]*Job{"a": nil}},
		`job "a" requires image and command`:                                           job(func(j *Job) { j.Command = []string{" "} }),
		`job "a": entrypoint requires a non-empty executable`:                          job(func(j *Job) { j.Entrypoint = []string{} }),
		`job "a": volumes are unsupported; use mounts`:                                 job(func(j *Job) { j.NoVolumes = &struct{}{} }),
		`job "a": invalid pullPolicy`:                                                  job(func(j *Job) { j.PullPolicy = "often" }),
		`job "a": invalid trigger`:                                                     job(func(j *Job) { j.Trigger = "never" }),
		`job "a": timeout must be at least 1s`:                                         job(func(j *Job) { j.Timeout = &short }),
		`job "a": attempts must be from 1 to 5`:                                        job(func(j *Job) { j.Attempts = 6 }),
		`job "a": successExitCodes must be distinct codes from 0 to 255`:               job(func(j *Job) { j.SuccessExitCodes = []int{1, 1} }),
		`job "a": successExitCodes must not be empty`:                                  job(func(j *Job) { j.SuccessExitCodes = []int{} }),
		`job "a" dependsOn: duplicate "web"`:                                           job(func(j *Job) { j.DependsOn = []string{"web", "web"} }),
		`job "a" afterJobs: invalid name "-"`:                                          job(func(j *Job) { j.AfterJobs = []string{"-"} }),
		`job "a": unknown service "gone"`:                                              job(func(j *Job) { j.DependsOn = []string{"gone"} }),
		`job "a": unknown afterJobs job "gone"`:                                        job(func(j *Job) { j.AfterJobs = []string{"gone"} }),
		`lifecycle dependency cycle involving j:a`:                                     job(func(j *Job) { j.AfterJobs = []string{"a"} }),
		`service "web" afterUp: unknown job "gone"`:                                    hooks(LifecycleHooks{AfterUp: []Hook{{Job: "gone"}}}),
		`service "web" afterUp: manual job "hand" can only be a beforeUp prerequisite`: hooks(LifecycleHooks{AfterUp: []Hook{{Job: "hand"}}}),
		`service "web" beforeUp: invalid onChange "often"`:                             hooks(LifecycleHooks{BeforeUp: []Hook{{Job: "a", OnChange: "often"}}}),
		`service "web" beforeDown: onChange is unsupported`:                            hooks(LifecycleHooks{BeforeDown: []Hook{{Job: "a", OnChange: "create"}}}),
		`service "web" beforeUp: overlapping job "a"`:                                  hooks(LifecycleHooks{BeforeUp: []Hook{{Job: "a"}, {Job: "a", OnChange: "replace"}}}),
		`service "web" afterDown: overlapping job "a"`:                                 hooks(LifecycleHooks{AfterDown: []Hook{{Job: "a"}, {Job: "a"}}}),
		``: hooks(LifecycleHooks{BeforeUp: []Hook{{Job: "a", OnChange: "create"}, {Job: "a", OnChange: "replace"}, {Job: "hand"}}, AfterUp: []Hook{{Job: "a"}}}),
	} {
		got := ""
		if err := validateLifecycle(cfg); err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
