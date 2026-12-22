package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

func fileSecretConfig() *config.DillConfig {
	return &config.DillConfig{Name: "demo", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "db"}}, Services: map[string]*config.Service{
		"app": {Image: "image", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0400}}},
	}}
}

func runSecretStack(t *testing.T, s *secretSpy, args ...string) error {
	t.Helper()
	var err error
	withTestRuntime(t, s, fileSecretConfig(), func() {
		_, _, err = captureCommand(t, "", func() error {
			return run(append([]string{"-p", "demo", "--engine", "docker", "--engine-socket", "/run/synthetic.sock", "--yes"}, args...))
		})
	})
	return err
}

// A stack must stay removable after its secret files are gone.
func TestRemovalNeedsNoSecretFiles(t *testing.T) {
	t.Setenv("DILL_SECRETS_DIR", "/nonexistent/secrets")
	for _, command := range []string{"down", "teardown", "stop", "rm"} {
		s := newSecretSpy()
		s.owned("demo_app", "app")
		s.live["demo_app"].SystemLabels[orchestrator.SecretFilesLabel] = "1"
		err := runSecretStack(t, s, command)
		var unavailable = secretFilesUnavailable(err) || errors.Is(err, config.ErrSecretUnavailable)
		if unavailable || command != "rm" && len(s.mutations()) == 0 {
			t.Fatalf("%s: %v %v", command, err, s.events)
		}
	}
}

func TestFileSecretStackRefusesBrokerContainers(t *testing.T) {
	t.Setenv("DILL_SECRETS_DIR", "/nonexistent/secrets")
	for _, label := range []string{orchestrator.SecretEnabledLabel, orchestrator.BrokerHandleLabel} {
		for _, command := range []string{"down", "teardown", "stop", "rm", "ps", "logs", "pull"} {
			s := newSecretSpy()
			s.owned("demo_app", "app")
			s.live["demo_app"].SystemLabels[label] = "true"
			if err := runSecretStack(t, s, command); !errors.Is(err, config.ErrSecretUnavailable) || len(s.mutations()) != 0 {
				t.Fatalf("%s/%s: %v %v", label, command, err, s.events)
			}
		}
	}
}

func TestStartingCommandsRequireSecretFiles(t *testing.T) {
	t.Setenv("DILL_SECRETS_DIR", "/nonexistent/secrets")
	for _, command := range []string{"up", "plan", "diff", "start", "restart"} {
		s := newSecretSpy()
		s.owned("demo_app", "app")
		err := runSecretStack(t, s, command)
		if err == nil || !strings.Contains(err.Error(), "SECRET_FILE_UNAVAILABLE: Secret files unavailable: db (missing).") || len(s.events) != 0 {
			t.Fatalf("%s: %v %v", command, err, s.events)
		}
	}
}

// An engine that cannot vouch for file ownership gets nothing.
func TestSecretFilesNeedASupportingEngine(t *testing.T) {
	if err := orchestrator.CheckSecretFilesSupported(context.Background(), newFakeEngine()); !errors.Is(err, orchestrator.ErrSecretFilesUnsupported) {
		t.Fatal(err)
	}
}

// The host agent's checked path: preview, then the bound apply of that preview.
func TestCheckedPathDeliversSecretFiles(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	if err := os.Chown(base, uid, gid); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DILL_SECRETS_DIR", base)
	root, err := secretfiles.NewRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	grant := secretfiles.Grant{UID: int64(uid), GID: int64(gid), Mode: 0400}
	store := func(value string) {
		t.Helper()
		if err := root.Write("app", "db", grant, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	f := newCoordinatedDocker(t, false)
	f.securityOptions = []string{"name=seccomp,profile=builtin"}
	cfg := syntheticConfig()
	cfg.Secrets = []config.SecretRequirement{{Name: "db"}}
	cfg.Services["web"].Secrets = []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", UID: int64(uid), GID: int64(gid), Mode: 0400}}
	useSyntheticConfig(t, cfg)

	review := func(action string) (preflight.Result, error) {
		var out bytes.Buffer
		err := runNamedPreview(context.Background(), namedPreviewArgs(f, action), &out)
		var result preflight.Result
		if decodeErr := json.Unmarshal(out.Bytes(), &result); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		return result, err
	}
	apply := func(action string, preview preflight.Result) {
		t.Helper()
		args := namedPreviewArgs(f, action)
		args[2] = "dill.operation/1"
		args = append(args, "--preflight-contract", preflight.Version, "--expect-preflight", *preview.SelectionDigest)
		result, code, stderr := captureOperation(t, "", args)
		if code != 0 || result.Outcome != "succeeded" {
			t.Fatalf("%s: code %d stderr %s result %+v", action, code, stderr, result)
		}
	}

	refused, err := review("up")
	if err == nil || len(refused.Errors) != 1 || refused.Errors[0].Code != "SECRET_UNAVAILABLE" || refused.Target != nil || f.writes != 0 {
		t.Fatalf("missing file: %v %+v", err, refused)
	}

	store("one")
	preview, err := review("up")
	if err != nil {
		t.Fatal(err, preview.Errors)
	}
	apply("up", preview)
	if len(f.bindMounts) != 1 || f.labels[orchestrator.SecretFilesLabel] != "1" {
		t.Fatal("secret file not mounted:", f.bindMounts, f.labels)
	}
	for _, action := range []string{"up", "start", "restart"} {
		again, err := review(action)
		if err != nil {
			t.Fatal(action, err, again.Errors)
		}
		if action == "up" && again.Resources[0].Action != "ensure-started" && again.Resources[1].Action != "ensure-started" {
			t.Fatalf("unchanged files planned a change: %+v", again.Resources)
		}
		apply(action, again)
	}

	store("two")
	changed, err := review("up")
	if err != nil {
		t.Fatal(err, changed.Errors)
	}
	if *changed.InputDigest == *preview.InputDigest {
		t.Fatal("content change kept the input digest")
	}
	apply("up", changed)

	// A file changed after review invalidates the reviewed selection.
	stale, err := review("up")
	if err != nil {
		t.Fatal(err)
	}
	store("three")
	args := namedPreviewArgs(f, "up")
	args[2] = "dill.operation/1"
	writes := f.writes
	result, code, _ := captureOperation(t, "", append(args, "--preflight-contract", preflight.Version, "--expect-preflight", *stale.SelectionDigest))
	if code != 1 || len(result.Errors) != 1 || result.Errors[0].Code != "PREFLIGHT_MISMATCH" || f.writes != writes {
		t.Fatalf("stale review: code %d %+v", code, result)
	}

	// Stopping and removing must work after a reboot has emptied the directory.
	recreate := func() {
		t.Helper()
		store("four")
		up, err := review("up")
		if err != nil {
			t.Fatal(err, up.Errors)
		}
		apply("up", up)
		if err := os.RemoveAll(filepath.Join(base, "app")); err != nil {
			t.Fatal(err)
		}
	}
	recreate()
	if result, code, stderr := captureOperation(t, "", f.args("stop")); code != 0 || result.Outcome != "succeeded" || f.running {
		t.Fatalf("unbound stop: code %d %s %+v", code, stderr, result)
	}
	stop, err := review("stop")
	if err != nil {
		t.Fatal(err, stop.Errors)
	}
	apply("stop", stop)
	if result, code, stderr := captureOperation(t, "", f.args("rm", "--yes")); code != 0 || f.exists {
		t.Fatalf("unbound rm: code %d %s %+v", code, stderr, result)
	}
	recreate()
	down, err := review("down")
	if err != nil {
		t.Fatal(err, down.Errors)
	}
	removal := namedPreviewArgs(f, "down")
	removal[2] = "dill.operation/1"
	// Down keeps the network, so this profile reports a partial outcome.
	if result, _, _ := captureOperation(t, "", append(removal, "--preflight-contract", preflight.Version, "--expect-preflight", *down.SelectionDigest)); result.Effects != "partial" || f.exists {
		t.Fatalf("down: %+v", result)
	}
}

// A down needs the secret files only for a down hook that runs a job granted
// one, directly or after it.
func TestDownHooksReadSecrets(t *testing.T) {
	grant := []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0400}}
	hook := func(job string) *config.LifecycleHooks {
		return &config.LifecycleHooks{BeforeDown: []config.Hook{{Job: job}}}
	}
	cfg := &config.DillConfig{
		Jobs: map[string]*config.Job{
			"plain":  {},
			"direct": {Secrets: grant},
			"chain":  {AfterJobs: []string{"direct"}},
			"manual": {Trigger: "manual", Secrets: grant},
		},
		Services: map[string]*config.Service{
			"none":   {},
			"plain":  {Hooks: hook("plain")},
			"direct": {Hooks: &config.LifecycleHooks{AfterDown: []config.Hook{{Job: "direct"}}}},
			"chain":  {Hooks: hook("chain")},
			"manual": {Hooks: hook("manual")},
			"up":     {Hooks: &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "direct"}}}},
		},
	}
	for _, tc := range []struct {
		services []string
		want     bool
	}{
		{nil, true},
		{[]string{"direct"}, true},
		{[]string{"chain"}, true},
		{[]string{"plain", "chain"}, true},
		{[]string{"none", "plain", "manual", "up"}, false},
		{[]string{"unknown"}, false},
	} {
		if got := downHooksReadSecrets(cfg, tc.services); got != tc.want {
			t.Errorf("services %v: got %v, want %v", tc.services, got, tc.want)
		}
	}
}

// Only a stack that asks for secrets needs a name that can own secret files.
func TestOtherStackNamesKeepDeploying(t *testing.T) {
	root, err := secretfiles.NewRoot("/nonexistent/secrets")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Resolve("My_Stack", &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "image"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Resolve("My_Stack", fileSecretConfig()); !secretFilesUnavailable(err) {
		t.Fatal(err)
	}
}
