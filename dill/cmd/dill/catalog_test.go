package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// runCatalogCommand runs `dill catalog` and fails the test if it opens an engine.
func runCatalogCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	oldFactory := engineFactory
	t.Cleanup(func() { engineFactory = oldFactory })
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		t.Error("catalog opened an engine")
		return nil, os.ErrInvalid
	}
	return captureCommand(t, "", func() error { return run(args) })
}

func catalogOutput(t *testing.T, args ...string) string {
	t.Helper()
	out, errOut, err := runCatalogCommand(t, args...)
	if err != nil || errOut != "" {
		t.Fatalf("catalog: %v %s", err, errOut)
	}
	return out
}

func TestCatalogGolden(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "catalog.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	pkl := filepath.Join("testdata", "catalog.pkl")
	for _, args := range [][]string{{"-f", pkl, "catalog"}, {"catalog", "-f", pkl, "--format", "json"}} {
		out := catalogOutput(t, args...)
		if out != string(want) {
			t.Errorf("%v:\n%s", args, out)
		}
		if strings.Contains(out, "not-in-the-catalog") {
			t.Errorf("%v: unpublished value in output", args)
		}
	}
}

func TestCatalogIgnoresEnvironmentValues(t *testing.T) {
	pkl := filepath.Join("testdata", "catalog.pkl")
	before := catalogOutput(t, "-f", pkl, "catalog")
	t.Setenv("DILL_CATALOG_TEST_TOKEN", "rotated")
	if after := catalogOutput(t, "-f", pkl, "catalog"); after != before {
		t.Errorf("an environment value changed the catalog:\n%s\n%s", before, after)
	}
}

func TestCatalogReportsImageAsWritten(t *testing.T) {
	dir := t.TempDir()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	pkl := filepath.Join(dir, "compose.pkl")
	for path, content := range map[string]string{
		pkl:                             "amends \"" + schema + "\"\nconfig { services { [\"app\"] { image = \"busybox:1.37\" } } }\n",
		filepath.Join(dir, "dill.lock"): "not a lock file",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out := catalogOutput(t, "-f", pkl, "-p", "named", "catalog")
	want := `{
  "version": "dill.catalog/1",
  "stack": "named",
  "services": [
    {
      "name": "app",
      "image": "busybox:1.37"
    }
  ]
}
`
	if out != want {
		t.Errorf("got:\n%s", out)
	}
}

func TestCatalogUsageAndFailuresPrintNothing(t *testing.T) {
	pkl := filepath.Join("testdata", "catalog.pkl")
	for _, args := range [][]string{
		{"-f", pkl, "catalog", "--format", "yaml"},
		{"-f", pkl, "catalog", "web"},
		{"-f", filepath.Join(t.TempDir(), "missing.pkl"), "catalog"},
	} {
		out, _, err := runCatalogCommand(t, args...)
		if err == nil || out != "" {
			t.Errorf("%v: err=%v out=%q", args, err, out)
		}
	}
}

// Secret declarations and grants, operator env values, command arguments, health
// check arguments and unlisted labels all carry the value; none of it is printed.
func TestSentinelNeverReachesCatalog(t *testing.T) {
	_, envFile := sentinelFixture(t)
	dir := filepath.Dir(envFile)
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	pkl := filepath.Join(dir, "secrets.pkl")
	body := "amends \"" + schema + `"
local value = read("env:DILL_SENTINEL_DB_PASSWORD")
config {
  name = "sentinel"
  secrets { new { name = "db-password" } }
  jobs { ["init"] { image = "busybox"; command = List("echo", value); environment { ["PASSWORD"] = value } } }
  services {
    ["app"] {
      image = "busybox"
      secrets { new { name = "db-password"; target = "/run/secrets/db" } }
      environment { ["DB_PASSWORD"] = value }
      entrypoint = List("sh", value)
      command = List("echo", value)
      labels { ["private.token"] = value; ["catalog.kind"] = "api" }
      healthcheck { test = new ShellTest { script = "check " + value } }
      ports { new { target = 80; published = 8080 } }
    }
  }
}
`
	if err := os.WriteFile(pkl, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runCatalogCommand(t, "-f", pkl, "--env-file", envFile, "catalog")
	if err != nil {
		t.Fatalf("catalog: %v %s", err, errOut)
	}
	assertNoSentinel(t, "catalog", out, errOut)
	for _, want := range []string{`"catalog.kind": "api"`, `"published": 8080`, `"test": "shell"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "db-password") {
		t.Errorf("secret name in catalog:\n%s", out)
	}
}
