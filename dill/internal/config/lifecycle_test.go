package config

import (
	"encoding/json"
	"strings"
	"testing"
)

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
		`service "web" check: overlapping job "a"`:                                     hooks(LifecycleHooks{Check: []string{"a", "a"}}),
		`service "web" check: unknown job "gone"`:                                      hooks(LifecycleHooks{Check: []string{"gone"}}),
		`service "web" check: manual job "hand" can only be a beforeUp prerequisite`:   hooks(LifecycleHooks{Check: []string{"hand"}}),
		`job "a" is a check, so it can be in no other hook`:                            hooks(LifecycleHooks{Check: []string{"a"}, AfterDown: []Hook{{Job: "a"}}}),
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

// A check job changes nothing, as far as that can be held to. One may need the
// service it checks: nothing waits for it.
func TestCheckRefusals(t *testing.T) {
	t.Parallel()
	mount := func(m string) []json.RawMessage { return []json.RawMessage{json.RawMessage(m)} }
	for want, change := range map[string]func(cfg *DillConfig){
		"": func(*DillConfig) {},
		`check job "a" cannot mount /data read-write`: func(cfg *DillConfig) {
			cfg.Jobs["a"].Mounts = mount(`{"type":"bind","source":"/srv","target":"/data"}`)
		},
		`check job "a" cannot mount /kept read-write`: func(cfg *DillConfig) {
			cfg.Jobs["a"].Mounts = mount(`{"type":"volume","volume":"kept","target":"/kept","readOnly":false}`)
		},
		`check job "a" can have device /dev/fuse only with permissions "r"`: func(cfg *DillConfig) {
			cfg.Jobs["a"].Devices = []Device{{HostPath: "/dev/fuse"}}
		},
		`check job "a" can have device /dev/null only with permissions "r"`: func(cfg *DillConfig) {
			cfg.Jobs["a"].Devices = []Device{{HostPath: "/dev/fuse", Permissions: "r"}, {HostPath: "/dev/null", Permissions: "rm"}}
		},
		`check job "a": afterJobs job "other" is not a check`: func(cfg *DillConfig) { cfg.Jobs["a"].AfterJobs = []string{"other"} },
		`job "b" is a check, so it can be in no other hook`: func(cfg *DillConfig) {
			cfg.Services["db"].Hooks = &LifecycleHooks{BeforeUp: []Hook{{Job: "b"}}}
		},
		// Read-only mounts and a tmpfs change nothing, and a check may follow one.
		" ": func(cfg *DillConfig) {
			cfg.Jobs["a"].AfterJobs = []string{"b"}
			cfg.Jobs["a"].Mounts = []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv","target":"/srv","readOnly":true}`),
				json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`)}
		},
	} {
		cfg := &DillConfig{
			Jobs: map[string]*Job{"a": {Image: "tool", Command: []string{"true"}, DependsOn: []string{"web"}},
				"b": {Image: "tool", Command: []string{"true"}}, "other": {Image: "tool", Command: []string{"true"}}},
			Services: map[string]*Service{"web": {Image: "web", Hooks: &LifecycleHooks{Check: []string{"a", "b"}}}, "db": {Image: "db"}},
		}
		cfg.Jobs["a"].DeclaredVolumes = map[string]VolumeDeclaration{"kept": {}}
		change(cfg)
		got := ""
		if err := validateLifecycle(cfg); err != nil {
			got = err.Error()
		}
		if got != strings.TrimSpace(want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
