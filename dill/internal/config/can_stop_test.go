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

func TestPklCanStopJobs(t *testing.T) {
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
}
`, schema, jobs, hooks)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	const in = `["a"] { runIn = "web"; command { "check" } %s }`
	const image = `["a"] { image = "alpine"; command { "true" } %s }`
	const canStop = `canStop { "a" }`

	cfg, err := load(fmt.Sprintf(in, `; user = "app"; timeout = 5.s`)+`; ["b"] { image = "alpine"; command { "true" }; dependsOn { "db" } }; ["c"] { runIn = "db"; command { "x" } }`,
		`canStop { "b"; "a"; "c" }`)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.CanStop("web"), []string{"b", "a", "c"}) || cfg.Jobs["a"].RunIn != "web" || cfg.Jobs["a"].Image != "" || cfg.Jobs["c"].RunIn != "db" {
		t.Fatalf("%+v", cfg.Jobs["a"])
	}

	for name, bad := range map[string]struct{ jobs, hooks, want string }{
		"neither":            {`["a"] { command { "x" } }`, canStop, `Job "a" has no image`},
		"a null image":       {`["a"] { image = null; command { "x" } }`, canStop, "requires image"},
		"both":               {fmt.Sprintf(in, `; image = "alpine"`), canStop, "cannot have an image"},
		"an unknown service": {`["a"] { runIn = "nope"; command { "x" } }`, canStop, "unknown service"},
		"no command":         {`["a"] { runIn = "web" }`, canStop, "command"},
		"a blank command":    {`["a"] { runIn = "web"; command { " " } }`, canStop, "command"},
		"not named":          {fmt.Sprintf(in, ""), "", "canStop hook has to name it"},
		"manual":             {fmt.Sprintf(in, `; trigger = "manual"`), canStop, "manual"},
		"scheduled":          {fmt.Sprintf(in, `; schedule { every = 1.h }`), canStop, "cannot set schedule"},
		"after jobs":         {fmt.Sprintf(in, `; afterJobs { "b" }`) + `; ["b"] { image = "alpine"; command { "true" } }`, canStop, "afterJobs"},
		"depends on":         {fmt.Sprintf(in, `; dependsOn { "db" }`), canStop, "dependsOn"},
		"attempts":           {fmt.Sprintf(in, `; attempts = 2`), canStop, "attempts"},
		"environment":        {fmt.Sprintf(in, `; environment { ["A"] = "b" }`), canStop, "environment"},
		"a mount":            {fmt.Sprintf(in, `; mounts { ["/data"] { volume = "data"; readOnly = true } }`), canStop, "cannot set mounts"},
		"an entrypoint":      {fmt.Sprintf(in, `; entrypoint { "sh" }`), canStop, "entrypoint"},
		"a pull policy":      {fmt.Sprintf(in, `; pullPolicy = "always"`), canStop, "pullPolicy"},
		"a memory limit":     {fmt.Sprintf(in, `; memLimit = 10.mib`), canStop, "memLimit"},
		"as a check":         {fmt.Sprintf(in, ""), canStop + `; check { "a" }`, "can be in no other hook"},
		"beforeUp too":       {fmt.Sprintf(in, ""), canStop + `; beforeUp { ["a"] {} }`, "can be in no other hook"},
		"beforeDown too":     {fmt.Sprintf(image, ""), canStop + `; beforeDown { "a" }`, "no other hook"},
		"afterUp too":        {fmt.Sprintf(image, ""), canStop + `; afterUp { ["a"] {} }`, "no other hook"},
		"a check too":        {fmt.Sprintf(image, ""), canStop + `; check { "a" }`, "can be in no other hook"},
		"an unknown job":     {"", `canStop { "nope" }`, "nope"},
		"a manual image job": {fmt.Sprintf(image, `; trigger = "manual"`), canStop, "cannot be manual"},
		"a writing job":      {fmt.Sprintf(image, `; mounts { ["/data"] { volume = "data" } }`), canStop, "read-write"},
		"other jobs after":   {fmt.Sprintf(image, `; afterJobs { "b" }`) + `; ["b"] { image = "alpine"; command { "true" } }`, canStop, "only have canStop jobs in afterJobs"},
	} {
		if _, err := load(bad.jobs, bad.hooks); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// canStop and its jobs are no part of the digest of the down hooks, which is a
// label of running containers.
func TestCanStopLeavesTheDownHookDigest(t *testing.T) {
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
	cfg.Services["web"].Hooks.CanStop = []string{"idle"}
	cfg.Jobs["idle"] = &Job{RunIn: "web", Command: []string{"true"}}
	if after, err := DownHookDigest(cfg, "web"); err != nil || after != before {
		t.Fatal(before, after, err)
	}
}
