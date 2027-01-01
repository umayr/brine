package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPklJobsAroundAStopAndAStart(t *testing.T) {
	t.Parallel()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(jobs, hooks string) (*DillConfig, error) {
		source := fmt.Sprintf(`amends "file://%s"
volumes { ["data"] {} }
jobs { %s }
services {
  ["web"] { image = "nginx"; restart = "no"; hooks { %s } }
  ["db"] { image = "postgres"; restart = "no" }
  ["vpn"] { image = "busybox"; restart = "no" }
  ["peer"] { image = "busybox"; restart = "no"; network { service = "vpn" }
    dependsOn { ["vpn"] { onReplace = "recreate" } }
    hooks { canStop { "p" }; beforeStop { "q" }; afterStart { "r" } } }
}
`, schema, jobs+`; ["p"] { runIn = "peer"; command { "x" } }; ["q"] { runIn = "peer"; command { "x" } }; ["r"] { runIn = "peer"; command { "x" } }`, hooks)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	const in = `["a"] { runIn = "web"; command { "save" } %s }`
	const image = `["a"] { image = "alpine"; command { "true" } %s }`

	// Both may change things, name one job, and have a canStop beside them.
	cfg, err := load(fmt.Sprintf(in, "")+`; ["b"] { image = "alpine"; command { "true" }; mounts { ["/data"] { volume = "data" } } }; ["c"] { runIn = "db"; command { "x" } }`,
		`canStop { "c" }; beforeStop { "b"; "a" }; afterStart { "a"; "b" }`)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.HookJobs("web", "beforeStop"), []string{"b", "a"}) || !slices.Equal(cfg.HookJobs("web", "afterStart"), []string{"a", "b"}) {
		t.Fatalf("%+v", cfg.Services["web"].Hooks)
	}

	for _, hook := range []string{"beforeStop", "afterStart"} {
		named := hook + ` { "a" }`
		for name, bad := range map[string]struct{ jobs, hooks, want string }{
			"manual":             {fmt.Sprintf(in, `; trigger = "manual"`), named, "cannot set trigger"},
			"a manual image job": {fmt.Sprintf(image, `; trigger = "manual"`), named, "manual"},
			"an unknown job":     {"", hook + ` { "nope" }`, "nope"},
			"asks too":           {fmt.Sprintf(in, ""), named + `; canStop { "a" }`, "can be in no other"},
			"a check too":        {fmt.Sprintf(image, ""), named + `; check { "a" }`, "can be in no other"},
			"in beforeUp too":    {fmt.Sprintf(in, ""), named + `; beforeUp { ["a"] {} }`, "only canStop, beforeStop and afterStart can name it"},
			"in afterUp":         {fmt.Sprintf(in, ""), `afterUp { ["a"] {} }`, "only canStop, beforeStop and afterStart can name it"},
			"in beforeDown":      {fmt.Sprintf(in, ""), `beforeDown { "a" }`, "only canStop, beforeStop and afterStart can name it"},
			"in afterDown":       {fmt.Sprintf(in, ""), `afterDown { "a" }`, "only canStop, beforeStop and afterStart can name it"},
			"depends on":         {fmt.Sprintf(in, `; dependsOn { "db" }`), named, "dependsOn"},
			"an environment":     {fmt.Sprintf(in, `; environment { ["A"] = "b" }`), named, "environment"},
		} {
			if _, err := load(bad.jobs, bad.hooks); err == nil || !strings.Contains(err.Error(), bad.want) {
				t.Errorf("%s %s: %v", hook, name, err)
			}
		}
	}
}

// The jobs of beforeStop and afterStart are no part of the digest of the down
// hooks, which is a label of running containers.
func TestStopAndStartHooksLeaveTheDownHookDigest(t *testing.T) {
	t.Parallel()
	cfg := &DillConfig{
		Name: "app", Engine: "docker",
		Services: map[string]*Service{"web": {Image: "nginx", Hooks: &LifecycleHooks{BeforeDown: []Hook{{Job: "bye"}}}}},
		Jobs:     map[string]*Job{"bye": {Image: "alpine", Command: []string{"true"}}},
	}
	before, err := DownHookDigest(cfg, "web")
	if err != nil || before == "" {
		t.Fatal(before, err)
	}
	cfg.Services["web"].Hooks.BeforeStop, cfg.Services["web"].Hooks.AfterStart = []string{"save"}, []string{"open"}
	cfg.Jobs["save"] = &Job{RunIn: "web", Command: []string{"true"}}
	cfg.Jobs["open"] = &Job{Image: "alpine", Command: []string{"true"}}
	if after, err := DownHookDigest(cfg, "web"); err != nil || after != before {
		t.Fatal(before, after, err)
	}
}
