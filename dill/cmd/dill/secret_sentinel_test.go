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
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Evidence for #16 (secret-safe change detection). A unique synthetic value is
// placed in a service environment variable (read from an operator env file, the
// way the host agent receives it) and in the content of a file secret. The
// offline commands must never print it. Log call sites are covered by
// TestLoggerCallSitesCarryNoConfigurationValues in internal/log.
// `dill config --show-env` is the only deliberate way to print them.
const (
	sentinelEnv  = "SENTINEL-ENV-6f1c0e52a9b3d874"
	sentinelFile = "SENTINEL-FILE-91d2b7a4c05e3f68"
)

const sentinelPkl = `output {
  renderer = new JsonRenderer {}
  value = new Dynamic {
    config = new Dynamic {
      name = "sentinel"
      engine = "docker"
      services = new Mapping {
        ["app"] = new Dynamic {
          image = "busybox"
          environment = new Mapping {
            ["DB_PASSWORD"] = read("env:DILL_SENTINEL_DB_PASSWORD")
            ["DATABASE_URL"] = "postgres://app:" + read("env:DILL_SENTINEL_DB_PASSWORD") + "@db/app"
          }
        }
      }
    }
  }
}
`

// sentinelEngine reports a container created from an earlier configuration, so
// planning has to describe a rotated value without printing it.
type sentinelEngine struct {
	*fakeEngine
	oldValue string
}

func (e *sentinelEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	live, err := e.fakeEngine.InspectConfig(context.Background(), name)
	if err != nil {
		return nil, err
	}
	live.Image = "busybox"
	live.SystemLabels["dill.stack"], live.SystemLabels["dill.service"] = "sentinel", "app"
	live.Env = map[string]string{"DB_PASSWORD": e.oldValue, "DATABASE_URL": "postgres://app:" + e.oldValue + "@db/app"}
	live.SystemLabels["dill.config-hash"] = strings.Repeat("0", 64)
	return live, nil
}

func sentinelFixture(t *testing.T) (pkl, envFile string) {
	t.Helper()
	dir := t.TempDir()
	pkl = filepath.Join(dir, "compose.pkl")
	envFile = filepath.Join(dir, "operator.env")
	secretFile := filepath.Join(dir, "db-password")
	for path, content := range map[string]string{
		pkl:        sentinelPkl,
		envFile:    "DILL_SENTINEL_DB_PASSWORD=" + sentinelEnv + "\n",
		secretFile: sentinelFile + "\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DILL_SENTINEL_DB_PASSWORD", "")
	os.Unsetenv("DILL_SENTINEL_DB_PASSWORD")
	return pkl, envFile
}

func assertNoSentinel(t *testing.T, what string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		for _, s := range []string{sentinelEnv, sentinelFile} {
			if strings.Contains(text, s) {
				t.Errorf("%s exposes %q:\n%s", what, s, text)
			}
		}
	}
}

func TestSentinelNeverReachesOfflineCommandOutput(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	for _, format := range []string{"text", "json"} {
		for _, command := range []string{"validate", "plan", "diff", "config"} {
			if command == "config" && format == "text" {
				continue
			}
			t.Run(command+"/"+format, func(t *testing.T) {
				unsetEngineSocket(t)
				oldFactory := engineFactory
				engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
					engine := newFakeEngine()
					engine.statuses["sentinel_app"] = &orchestrator.ContainerStatus{Name: "sentinel_app", State: "running"}
					return &sentinelEngine{fakeEngine: engine, oldValue: "SENTINEL-OLD-0a1b2c3d"}, nil
				}
				t.Cleanup(func() { engineFactory = oldFactory })
				args := []string{"-f", pkl, "--env-file", envFile, command, "--format", format}
				out, errOut, err := captureCommand(t, "", func() error { return run(args) })
				if (command == "plan" || command == "diff") && !strings.Contains(out, "env.DB_PASSWORD") {
					t.Fatalf("fixture did not plan a rotation (err=%v):\n%s", err, out)
				}
				assertNoSentinel(t, command+" "+format, out, errOut, errString(err))
			})
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The same env value reaches plan as a changed value, never as text, and the
// hash entry carries only digests.
func TestSentinelPlanJSONShape(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	unsetEngineSocket(t)
	oldFactory := engineFactory
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		engine := newFakeEngine()
		engine.statuses["sentinel_app"] = &orchestrator.ContainerStatus{Name: "sentinel_app", State: "running"}
		return &sentinelEngine{fakeEngine: engine, oldValue: "SENTINEL-OLD-0a1b2c3d"}, nil
	}
	t.Cleanup(func() { engineFactory = oldFactory })
	out, _, _ := captureCommand(t, "", func() error {
		return run([]string{"-f", pkl, "--env-file", envFile, "plan", "--format", "json"})
	})
	var p struct {
		Changes []struct {
			Diffs []struct{ Field, Before, After string }
		}
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil || len(p.Changes) != 1 {
		t.Fatalf("plan json: %v\n%s", err, out)
	}
	seen := 0
	for _, d := range p.Changes[0].Diffs {
		switch d.Field {
		case "env.DB_PASSWORD", "env.DATABASE_URL":
			seen++
			if d.Before != "[redacted]" || d.After != "[redacted]" {
				t.Errorf("env diff: %+v", d)
			}
		case "config_hash":
			if len(d.After) != 64 {
				t.Errorf("hash diff: %+v", d)
			}
		}
	}
	if seen != 2 {
		t.Errorf("want redacted diffs for DB_PASSWORD and DATABASE_URL, saw %d:\n%s", seen, out)
	}
}

func TestSentinelFileSecretNeverReachesOfflineCommandOutput(t *testing.T) {
	_, _ = sentinelFixture(t)
	cfg := &config.DillConfig{Name: "sentinel", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "db"}}, Services: map[string]*config.Service{
		"app": {Image: "busybox", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 256}}},
	}}
	for _, command := range []string{"validate", "plan", "diff", "config"} {
		t.Run(command, func(t *testing.T) {
			withTestRuntime(t, newFakeEngine(), cfg, func() {
				out, errOut, err := captureCommand(t, "", func() error { return run([]string{command}) })
				assertNoSentinel(t, command, out, errOut, errString(err))
			})
		})
	}
}

// `config` redacts every environment value in both formats; --show-env is the
// explicit opt-in that prints them.
func TestSentinelConfigCommandRedactsEnvironment(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	for _, format := range []string{"json", "yaml"} {
		config := func(extra ...string) string {
			args := append([]string{"-f", pkl, "--env-file", envFile, "config", "--format", format}, extra...)
			out, errOut, err := captureCommand(t, "", func() error { return run(args) })
			if err != nil || errOut != "" {
				t.Fatalf("config: %v %s", err, errOut)
			}
			return out
		}
		out := config()
		assertNoSentinel(t, "config "+format, out)
		if !strings.Contains(out, "DB_PASSWORD") || !strings.Contains(out, "DATABASE_URL") || strings.Count(out, "[redacted]") != 2 {
			t.Errorf("%s: want both keys redacted:\n%s", format, out)
		}
		if out := config("--show-env"); !strings.Contains(out, sentinelEnv) || strings.Contains(out, "[redacted]") {
			t.Errorf("%s: --show-env must print values:\n%s", format, out)
		}
	}
}

func TestConfigCommandRedactsJobEnvironment(t *testing.T) {
	cfg := testConfig()
	cfg.Jobs = map[string]*config.Job{"init": {Image: "busybox", Environment: map[string]string{"TOKEN": sentinelEnv, "EMPTY": ""}}}
	withTestRuntime(t, newFakeEngine(), cfg, func() {
		out, _, err := captureCommand(t, "", func() error { return run([]string{"config"}) })
		if err != nil || !strings.Contains(out, `"TOKEN": "[redacted]"`) || !strings.Contains(out, `"EMPTY": ""`) {
			t.Fatalf("job env: %v\n%s", err, out)
		}
		assertNoSentinel(t, "config jobs", out)
	})
}

// Debug logging at full verbosity across deploy, plan and diff.
func TestSentinelNeverReachesLogs(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	var logs bytes.Buffer
	logger.SetOutput(&logs)
	logger.Init(4)
	t.Cleanup(func() { logger.SetOutput(os.Stderr); logger.Init(0) })
	for _, command := range []string{"up", "plan", "diff"} {
		unsetEngineSocket(t)
		oldFactory := engineFactory
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return newFakeEngine(), nil }
		out, errOut, err := captureCommand(t, "", func() error {
			return run([]string{"-f", pkl, "--env-file", envFile, command})
		})
		engineFactory = oldFactory
		assertNoSentinel(t, command, out, errOut, errString(err), logs.String())
	}
	if logs.Len() == 0 {
		t.Fatal("no log lines captured")
	}
}

// Operation results carry Dill's fixed text only, even when the engine or Pkl
// error holds the value. captureOperation fails on any "SENTINEL" in its output.
func TestSentinelNeverReachesOperationResults(t *testing.T) {
	pkl, _ := sentinelFixture(t)
	t.Setenv("DILL_SENTINEL_DB_PASSWORD", sentinelEnv)
	mistyped := mistypedPkl(t)
	for _, tc := range []struct{ command, file, outcome string }{
		{"validate", pkl, "succeeded"},
		{"plan", pkl, "changes"},
		{"diff", pkl, "changes"},
		{"up", pkl, "succeeded"},
		{"validate", mistyped, "failed"},
		{"up", mistyped, "failed"},
	} {
		unsetEngineSocket(t)
		oldFactory := engineFactory
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return newFakeEngine(), nil }
		result, _, stderr := captureOperation(t, "", operationArgs(tc.command, "docker", "-f", tc.file))
		engineFactory = oldFactory
		if result.Outcome != tc.outcome || stderr != "" {
			t.Errorf("%s: %+v %q", tc.command, result, stderr)
		}
	}
	engine := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: errors.New("engine said " + sentinelEnv)}
	engine.statuses["app_app"] = &orchestrator.ContainerStatus{Name: "app_app", State: "exited"}
	unsetEngineSocket(t)
	oldFactory := engineFactory
	t.Cleanup(func() { engineFactory = oldFactory })
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return engine, nil }
	if result, _, _ := captureOperation(t, "", operationArgs("stop", "docker", "-f", pkl)); len(result.Errors) == 0 {
		t.Errorf("want a failed stop: %+v", result)
	}
}

// The preview the agent returns over HTTPS is this document.
func TestSentinelNeverReachesPreview(t *testing.T) {
	for _, action := range []string{"up", "start", "restart", "stop", "down"} {
		f := newCoordinatedDocker(t, true)
		cfg := syntheticConfig()
		cfg.Services["web"].Environment = map[string]string{"DB_PASSWORD": sentinelEnv}
		useSyntheticConfig(t, cfg)
		var out bytes.Buffer
		if err := runNamedPreview(context.Background(), namedPreviewArgs(f, action), &out); err != nil {
			t.Fatalf("%s: %v %s", action, err, out.String())
		}
		assertNoSentinel(t, "preview "+action, out.String())
	}
}

// A variable the stack's env file does not define stops the command before an
// engine is opened, and the error names the variable.
func TestMissingEnvVariableFailsBeforeEngine(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	if err := os.WriteFile(envFile, []byte("OTHER="+sentinelEnv+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTHER", "")
	unsetEngineSocket(t)
	oldFactory := engineFactory
	t.Cleanup(func() { engineFactory = oldFactory })
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		t.Fatal("engine opened with a missing variable")
		return nil, nil
	}
	for _, command := range []string{"up", "plan", "diff"} {
		out, errOut, err := captureCommand(t, "", func() error {
			return run([]string{"-f", pkl, "--env-file", envFile, command})
		})
		if err == nil || !strings.Contains(err.Error(), "DILL_SENTINEL_DB_PASSWORD") {
			t.Fatalf("%s: %v", command, err)
		}
		assertNoSentinel(t, command, out, errOut, err.Error())
	}
}

// mistypedPkl puts the operator value into a field of the wrong type, so Pkl's
// own diagnostic quotes it.
func mistypedPkl(t *testing.T) string {
	t.Helper()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	pkl := filepath.Join(t.TempDir(), "compose.pkl")
	body := "amends \"" + schema + "\"\nconfig {\n  name = \"x\"\n  engine = \"docker\"\n  services { [\"app\"] { image = \"busybox\"\n restart = read(\"env:DILL_SENTINEL_DB_PASSWORD\") } }\n}\n"
	if err := os.WriteFile(pkl, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return pkl
}

// Known limit (class a): a Pkl type error quotes the offending value and its
// source line, so an operator env value that lands in a mistyped field is
// printed by the CLI (text, `error` in JSON, and -v logs). The HTTPS agent never
// forwards it: previews return a fixed message and the status error vocabulary
// is closed (see internal/agentcmd/deployment_status_errors.go). Recorded in
// docs/config-hash-policy.md; flip this test if the evaluator error is redacted.
func TestEvaluatorTypeErrorQuotesOffendingValue(t *testing.T) {
	_, envFile := sentinelFixture(t)
	pkl := mistypedPkl(t)
	out, _, err := captureCommand(t, "", func() error {
		return run([]string{"-f", pkl, "--env-file", envFile, "validate", "--format", "json"})
	})
	if err == nil || !strings.Contains(out, sentinelEnv) {
		t.Fatalf("evaluator error no longer quotes the value (err=%v):\n%s", err, out)
	}
}
