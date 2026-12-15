package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// Evidence for #16 (secret-safe change detection). A unique synthetic value is
// placed in a service environment variable (read from an operator env file, the
// way the host agent receives it) and in the content of a file secret. The
// offline commands must never print it. Log call sites are covered by
// TestLoggerCallSitesCarryNoConfigurationValues in internal/log.
// `dill config` is the documented exception for environment values: it dumps
// the evaluated configuration, see TestConfigCommandDumpsEvaluatedEnvironment.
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
		for _, command := range []string{"validate", "plan", "diff"} {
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
				if command != "validate" && !strings.Contains(out, "env.DB_PASSWORD") {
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

// `config` prints the evaluated configuration, including environment values.
// This pins that scope so a change is deliberate; the sentinel above is the
// reason it is not run over the env fixture.
func TestConfigCommandDumpsEvaluatedEnvironment(t *testing.T) {
	pkl, envFile := sentinelFixture(t)
	out, _, err := captureCommand(t, "", func() error {
		return run([]string{"-f", pkl, "--env-file", envFile, "config"})
	})
	if err != nil || !strings.Contains(out, sentinelEnv) {
		t.Fatalf("config no longer dumps evaluated environment values (err=%v):\n%s", err, out)
	}
}

// Known limit (class a): a Pkl type error quotes the offending value and its
// source line, so an operator env value that lands in a mistyped field is
// printed by the CLI (text, `error` in JSON, and -v logs). The HTTPS agent never
// forwards it: previews return a fixed message and the status error vocabulary
// is closed (see internal/agentcmd/deployment_status_errors.go). Recorded in
// docs/config-hash-policy.md; flip this test if the evaluator error is redacted.
func TestEvaluatorTypeErrorQuotesOffendingValue(t *testing.T) {
	_, envFile := sentinelFixture(t)
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	pkl := filepath.Join(t.TempDir(), "compose.pkl")
	body := "amends \"" + schema + "\"\nconfig {\n  name = \"x\"\n  engine = \"docker\"\n  services { [\"app\"] { image = \"busybox\"\n restart = read(\"env:DILL_SENTINEL_DB_PASSWORD\") } }\n}\n"
	if err := os.WriteFile(pkl, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureCommand(t, "", func() error {
		return run([]string{"-f", pkl, "--env-file", envFile, "validate", "--format", "json"})
	})
	if err == nil || !strings.Contains(out, sentinelEnv) {
		t.Fatalf("evaluator error no longer quotes the value (err=%v):\n%s", err, out)
	}
}
