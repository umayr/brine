package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

const syntheticPrivateDiagnostic = "SYNTHETIC-PRIVATE-DIAGNOSTIC"

func TestSecretMainHelper(t *testing.T) {
	mode := os.Getenv("DILL_SECRET_MAIN_TEST")
	if mode == "" {
		return
	}
	for i, a := range os.Args {
		if a == "--" {
			os.Args = append([]string{"dill"}, os.Args[i+1:]...)
			break
		}
	}
	switch mode {
	case "static":
		configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
			panic("static discovery evaluated config")
		}
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			panic("static discovery opened engine")
		}
	case "disabled-unknown":
		configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
			return nil, config.ErrSecretUnavailable
		}
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			panic("unknown secret source opened engine")
		}
	case "disabled-grants", "disabled-requirement":
		configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
			if mode == "disabled-requirement" {
				c := testConfig()
				c.Secrets = []config.SecretRequirement{{Name: "db"}}
				return c, nil
			}
			return secretConfig(), nil
		}
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			panic("declared secrets opened engine")
		}
	case "sdk", "sdk-grants":
		configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
			if mode == "sdk-grants" {
				return secretConfig(), nil
			}
			return testConfig(), nil
		}
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			logger.Debug(syntheticPrivateDiagnostic)
			logrus.Error(syntheticPrivateDiagnostic)
			return nil, errors.New(syntheticPrivateDiagnostic)
		}
	case "cleanup", "cleanup-unowned":
		configLoader = func(ctx context.Context, path string, _ bool) (*config.DillConfig, error) {
			os.WriteFile(os.Getenv("DILL_TEST_LOADER_MARKER"), []byte("called"), 0600)
			return config.Load(ctx, path)
		}
		e := newSecretSpy()
		e.owned("demo_app", "app")
		e.live["demo_app"].SystemLabels[orchestrator.SecretEnabledLabel] = "true"
		if mode == "cleanup-unowned" {
			e.live["demo_app"].SystemLabels["dill.managed"] = "false"
		}
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			return &cleanupRecordingEngine{e}, nil
		}
	default:
		configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
			logger.Debug(syntheticPrivateDiagnostic)
			logrus.Error(syntheticPrivateDiagnostic)
			return nil, fmt.Errorf("pkl eval: %s", syntheticPrivateDiagnostic)
		}
	}
	main()
}
func secretMain(t *testing.T, mode string, policy bool, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestSecretMainHelper$", "--"}, args...)...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DILL_SECRET_POLICY=") && !strings.HasPrefix(entry, "DILL_SECRET_MAIN_TEST=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "DILL_SECRET_MAIN_TEST="+mode)
	if policy {
		cmd.Env = append(cmd.Env, "DILL_SECRET_POLICY=/synthetic/policy")
	}
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	return out.String(), stderr.String(), code
}

// Persist only synthetic engine-call names for subprocess cleanup assertions.
type cleanupRecordingEngine struct{ *secretSpy }

func (e *cleanupRecordingEngine) Close() error {
	return os.WriteFile(os.Getenv("DILL_TEST_CLEANUP_EVENTS"), []byte(strings.Join(e.events, "\n")), 0600)
}

// pull creates no containers, so it neither needs nor reads the secret files.
func TestPullAcceptsGrantsWithoutFiles(t *testing.T) {
	oldLoad, oldEngine := configLoader, engineFactory
	defer func() { configLoader, engineFactory = oldLoad, oldEngine }()
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) { return secretConfig(), nil }
	opened := errors.New("engine reached")
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		return nil, opened
	}
	if err := run([]string{"pull"}); !errors.Is(err, opened) {
		t.Fatalf("pull stopped before the engine: %v", err)
	}
}

// Removed selectors and the retired environment variable have no special
// meaning: a flag is an ordinary unknown flag (exit 2) and the environment is
// ignored. The static helper panics if config or an engine is touched.
func TestRemovedSecretSelectorsAreOrdinaryUnknowns(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--secret-target=", "up"},
		{"--secret-bindings=", "up"},
		{"--proof-key-file=", "plan"},
		{"--proof-file=", "plan"},
		{"up", "--secret-target", "synthetic"},
		{"plan", "--proof-file", "/synthetic"},
		{"validate", "--secret-bindings=/synthetic"},
		{"up", "--alpha-disposable"},
		{"up", "--alpha-disposable=false"},
	} {
		out, stderr, code := secretMain(t, "static", false, args...)
		if code != 2 || out != "" || !strings.Contains(stderr, "flag provided but not defined") {
			t.Fatalf("%v: code=%d out=%q stderr=%q", args, code, out, stderr)
		}
	}
	for _, args := range [][]string{{"secrets", "check"}, {"secret-capabilities"}} {
		out, stderr, code := secretMain(t, "static", false, args...)
		if code != 2 || out != "" || !strings.Contains(stderr, "unknown command") {
			t.Fatalf("%v: code=%d out=%q stderr=%q", args, code, out, stderr)
		}
	}
	// The retired variable no longer changes behaviour or diagnostics.
	withEnv, _, withCode := secretMain(t, "pkl", true, "fmt")
	without, _, withoutCode := secretMain(t, "pkl", false, "fmt")
	if withCode != withoutCode || withEnv != without {
		t.Fatalf("DILL_SECRET_POLICY changed behaviour: %d/%d", withCode, withoutCode)
	}
}
