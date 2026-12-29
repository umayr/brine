package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLifecycleActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf(`amends "file://%s"
jobs { ["prepare"] { image = "alpine"; command { "true" } } }
services { ["web"] { image = "nginx"; restart = "no"; hooks { beforeUp { ["prepare"] {} } } } }
`, schema)
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Services["web"].Hooks.BeforeUp; len(got) != 1 || got[0].Job != "prepare" || got[0].OnChange != "createOrReplace" {
		t.Fatalf("hooks: %#v", got)
	}
}

func TestLifecycleCombinedCycle(t *testing.T) {
	t.Parallel()
	cfg := &DillConfig{Services: map[string]*Service{"web": {Hooks: &LifecycleHooks{BeforeUp: []Hook{{Job: "one"}}}}, "db": {DependsOn: []string{"web"}}}, Jobs: map[string]*Job{"one": {Image: "alpine", Command: []string{"true"}, AfterJobs: []string{"two"}}, "two": {Image: "alpine", Command: []string{"true"}, DependsOn: []string{"db"}}}}
	if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle, got %v", err)
	}
}

func TestHookMissingJob(t *testing.T) {
	t.Parallel()
	var h LifecycleHooks
	if err := decodeStrict([]byte(`{"beforeUp":[{}]}`), &h); err == nil {
		t.Fatal("missing job accepted")
	}
}

func TestOldBasicExampleActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	if _, err := Load(context.Background(), "../../examples/basic/compose.pkl"); err != nil {
		t.Fatal(err)
	}
}

func TestJobFieldsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	// A job run before or after the start has settings; one around the stop has
	// none, and is its name alone.
	hook := func(phase string) string {
		if strings.HasSuffix(phase, "Up") {
			return phase + ` { ["prepare"] {} }`
		}
		return phase + ` { "prepare" }`
	}
	load := func(job, hooks string) (*DillConfig, error) {
		source := fmt.Sprintf(`amends "file://%s"
jobs { ["prepare"] { image = "alpine"; command { "true" }; %s } }
services { ["web"] { image = "nginx"; restart = "no"; hooks { %s } } }
`, schema, job, hook(hooks))
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	// Rendered defaults stay out of the job and down-hook digests.
	cfg, err := load("", "beforeDown")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cfg.Jobs["prepare"])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"trigger", "timeout", "successExitCodes", "attempts"} {
		if strings.Contains(string(encoded), field) {
			t.Fatalf("default %s encoded: %s", field, encoded)
		}
	}
	cfg, err = load(`trigger = "manual"; timeout = 2.min; successExitCodes = new Listing { 2 }; attempts = 5`, "beforeUp")
	if err != nil {
		t.Fatal(err)
	}
	if j := cfg.Jobs["prepare"]; !j.Manual() || j.Timeout == nil || *j.Timeout != 120 || j.Succeeded(0) || !j.Succeeded(2) || j.Attempts != 5 {
		t.Fatalf("job: %+v", j)
	}
	for _, bad := range []string{`attempts = 0`, `attempts = 6`, `successExitCodes = new Listing {}`, `successExitCodes { 256 }`, `timeout = 0.s`, `timeout = 1500.ms`, `trigger = "never"`} {
		if _, err := load(bad, "beforeUp"); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, phase := range []string{"afterUp", "beforeDown", "afterDown"} {
		if _, err := load(`trigger = "manual"`, phase); err == nil || !strings.Contains(err.Error(), "beforeUp prerequisite") {
			t.Errorf("manual %s: %v", phase, err)
		}
	}
}

// The schema refuses what a check may not be, before Dill does.
func TestPklCheckJobs(t *testing.T) {
	t.Parallel()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(job, hooks string) (*DillConfig, error) {
		source := fmt.Sprintf(`amends "file://%s"
volumes { ["data"] {} }
jobs { ["a"] { image = "alpine"; command { "true" }; %s }; ["b"] { image = "alpine"; command { "true" } } }
services { ["web"] { image = "nginx"; restart = "no"; environment { ["check"] = "kept" }; hooks { %s } } }
`, schema, job, hooks)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	cfg, err := load(`dependsOn { "web" }; afterJobs { "b" }; mounts { ["/data"] { volume = "data"; readOnly = true }; ["/tmp"] { tmpfs = true } }; devices { new { hostPath = "/dev/fuse"; permissions = "r" } }`, `check { "b"; "a" }`)
	if err != nil {
		t.Fatal(err)
	}
	web := cfg.Services["web"]
	if !slices.Equal(web.Hooks.Check, []string{"b", "a"}) || web.Environment["check"] != "kept" {
		t.Fatal(web.Hooks.Check, web.Environment)
	}
	for _, bad := range []struct{ job, hooks, want string }{
		{`trigger = "manual"`, `check { "a" }`, "cannot be manual"},
		{`mounts { ["/data"] { volume = "data" } }`, `check { "a" }`, "read-write"},
		{`mounts { ["/data"] { bind = "/srv"; readOnly = false } }`, `check { "a" }`, "read-write"},
		{`devices { new { hostPath = "/dev/fuse" } }`, `check { "a" }`, "only with permissions"},
		{`devices { new { hostPath = "/dev/fuse"; permissions = "rw" } }`, `check { "a" }`, "only with permissions"},
		{`afterJobs { "b" }`, `check { "a" }`, "only have checks in afterJobs"},
		{``, `check { "a" }; beforeUp { ["a"] {} }`, "no other hook"},
		{``, `check { "a" }; afterUp { ["a"] {} }`, "no other hook"},
		{``, `check { "a" }; beforeDown { "a" }`, "no other hook"},
		{``, `check { "a" }; afterDown { "a" }`, "no other hook"},
	} {
		if _, err := load(bad.job, bad.hooks); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s %s: %v", bad.job, bad.hooks, err)
		}
	}
}
