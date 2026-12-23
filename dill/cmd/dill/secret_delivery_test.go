package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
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
		var missing *secretfiles.UnavailableError
		if errors.As(err, &missing) || errors.Is(err, config.ErrSecretUnavailable) || command != "rm" && len(s.mutations()) == 0 {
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
