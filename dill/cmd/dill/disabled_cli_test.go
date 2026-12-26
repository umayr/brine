package main

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestDisabledDeclaredSecretsBeforeEngine(t *testing.T) {
	for _, mode := range []string{"disabled-grants", "disabled-requirement"} {
		// The helper evaluates a declaration and panics if an engine is opened.
		out, stderr, code := secretMain(t, mode, false, "-p", "demo", "--engine", "docker", "doctor")
		if code != 1 || out != "" || stderr != config.ErrSecretUnavailable.Error()+"\n" {
			t.Fatalf("%s/doctor: code=%d out=%q stderr=%q", mode, code, out, stderr)
		}
	}
	// A granted secret without its file stops deployment before an engine. The
	// default folder is behind a link on macOS, which is refused as such.
	t.Setenv("DILL_SECRETS_DIR", "/nonexistent/secrets")
	for _, command := range []string{"up", "plan", "start", "restart"} {
		out, stderr, code := secretMain(t, "disabled-grants", false, "-p", "demo", "--engine", "docker", command)
		if code != 1 || out != "" || !strings.Contains(stderr, "SECRET_FILE_UNAVAILABLE: Secret files unavailable: db (missing).") {
			t.Fatalf("%s: code=%d out=%q stderr=%q", command, code, out, stderr)
		}
	}
}

func TestDisabledHistoryCannotBecomeOrdinaryUp(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"demo_app", "old-custom-name"} {
		for _, marker := range []string{"true", "false", "malformed"} {
			t.Run(name+"/"+marker, func(t *testing.T) {
				s := newSecretSpy()
				s.owned(name, "app")
				s.live[name].SystemLabels[orchestrator.SecretEnabledLabel] = marker
				cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image", PullPolicy: "always"}}}
				err := runUpConfig(context.Background(), commandOptions{Quiet: true}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { return s, nil })
				if !errors.Is(err, config.ErrSecretUnavailable) || len(s.mutations()) != 0 {
					t.Fatalf("err=%v events=%v", err, s.events)
				}
			})
		}
	}
}

func TestDisabledDeclaredRequirementWithoutGrant(t *testing.T) {
	cfg := testConfig()
	cfg.Secrets = []config.SecretRequirement{{Name: "db"}}
	withTestRuntime(t, newSecretSpy(), cfg, func() {
		for _, command := range []string{"up", "down", "stop"} {
			err := run([]string{"-p", "demo", "--engine", "docker", command})
			if !errors.Is(err, config.ErrSecretUnavailable) {
				t.Fatalf("%s: %v", command, err)
			}
		}
	})
}

func TestDisabledUnknownSecretClassificationNeverFallsBack(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"down", "stop", "up", "doctor"} {
		out, stderr, code := secretMain(t, "disabled-unknown", false, "-p", "demo", "--engine", "docker", command)
		if code != 1 || out != "" || stderr != config.ErrSecretUnavailable.Error()+"\n" {
			t.Fatalf("%s: %d %q", command, code, out+stderr)
		}
	}
}

type unreadableOrphan struct {
	*secretSpy
	inspectErr error
}

func (s unreadableOrphan) ListStack(context.Context, string) ([]string, error) {
	return []string{"demo_unknown"}, nil
}
func (s unreadableOrphan) InspectConfig(ctx context.Context, name string) (*orchestrator.LiveConfig, error) {
	if name == "demo_unknown" && s.inspectErr != nil {
		return nil, s.inspectErr
	}
	return s.secretSpy.InspectConfig(ctx, name)
}
func TestDisabledUnknownOrphanCannotBePruned(t *testing.T) {
	t.Parallel()
	s := newSecretSpy()
	cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image", PullPolicy: "always"}}}
	err := runUpConfig(context.Background(), commandOptions{Quiet: true}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) {
		return unreadableOrphan{secretSpy: s}, nil
	})
	if !errors.Is(err, orchestrator.ErrNotFound) || len(s.mutations()) != 0 {
		t.Fatalf("err=%v events=%v", err, s.events)
	}
}

func TestUnknownOrphanInspectionErrorClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, context.Canceled.Error()},
		{context.DeadlineExceeded, context.DeadlineExceeded.Error()},
		{orchestrator.ErrNotFound, "stack container inspection: " + orchestrator.ErrNotFound.Error()},
		{fs.ErrPermission, "stack container inspection: " + fs.ErrPermission.Error()},
		{errors.New("private engine diagnostic"), "stack container inspection unavailable"},
	} {
		s := newSecretSpy()
		cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{"app": {Image: "image", PullPolicy: "always"}}}
		err := runUpConfig(context.Background(), commandOptions{Quiet: true}, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) {
			return unreadableOrphan{secretSpy: s, inspectErr: tc.err}, nil
		})
		if err == nil || err.Error() != "computing plan: "+tc.want || len(s.mutations()) != 0 {
			t.Fatalf("input=%v err=%v events=%v", tc.err, err, s.events)
		}
		if (tc.err == context.Canceled || tc.err == context.DeadlineExceeded || tc.err == orchestrator.ErrNotFound || tc.err == fs.ErrPermission) && !errors.Is(err, tc.err) {
			t.Fatalf("context classification lost: %v", err)
		}
	}
}
