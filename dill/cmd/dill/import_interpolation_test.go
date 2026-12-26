package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	importer "github.com/umayr/brine/dill/internal/import"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Imported Compose interpolation is evaluated by the real Pkl evaluator from
// --env-file values; plan uses a fake engine, so nothing is mutated.
func TestPlanImportedComposeInterpolation(t *testing.T) {
	if _, err := config.Load(context.Background(), filepath.Join(t.TempDir(), "missing.pkl")); err != nil && strings.Contains(err.Error(), "pkl not found") {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	compose := `services:
  web:
    image: nginx
    environment:
      A_VAL: ${DT_IMPORT_A}
      B_VAL: "${DT_IMPORT_B:?need B}"
      C_VAL: "${DT_IMPORT_C:-dflt}"
      D_VAL: "$$X"
      DB_PASSWORD: "${DT_IMPORT_PW}"
`
	generated, err := importer.ConvertWithOptions(strings.NewReader(compose), schema, importer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pkl := filepath.Join(dir, "compose.pkl")
	if err := os.WriteFile(pkl, generated, 0600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"DT_IMPORT_A", "DT_IMPORT_B", "DT_IMPORT_C", "DT_IMPORT_PW"} {
		t.Setenv("DILL_VAR_"+k, "")
		os.Unsetenv("DILL_VAR_" + k)
	}
	unsetEngineSocket(t)
	oldFactory := engineFactory
	engine := newFakeEngine()
	engine.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "running"}
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return engine, nil }
	t.Cleanup(func() { engineFactory = oldFactory })
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	good := write("good.env", "DILL_VAR_DT_IMPORT_A=alpha\nDILL_VAR_DT_IMPORT_B=bravo\nDILL_VAR_DT_IMPORT_PW=hunter2-secret\n")
	out, _, err := captureCommand(t, "", func() error { return run([]string{"-p", "app", "-f", pkl, "--env-file", good, "plan"}) })
	if !errors.Is(err, errPlanHasChanges) {
		t.Fatalf("expected plan changes, got %v\n%s", err, out)
	}
	for _, key := range []string{"env.A_VAL", "env.B_VAL", "env.C_VAL", "env.D_VAL", "env.DB_PASSWORD"} {
		if !strings.Contains(out, key) {
			t.Errorf("plan lacks %q:\n%s", key, out)
		}
	}
	for _, value := range []string{"alpha", "bravo", "dflt", "$X", "hunter2-secret"} {
		if strings.Contains(out, value) {
			t.Errorf("plan prints env value %q:\n%s", value, out)
		}
	}

	// Missing B fails closed before any engine access, naming the variable.
	for _, k := range []string{"DT_IMPORT_A", "DT_IMPORT_B", "DT_IMPORT_PW"} {
		os.Unsetenv("DILL_VAR_" + k)
	}
	missing := write("missing.env", "DILL_VAR_DT_IMPORT_A=alpha\nDILL_VAR_DT_IMPORT_PW=hunter2-secret\n")
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		t.Fatal("engine opened although configuration failed")
		return nil, nil
	}
	out, _, err = captureCommand(t, "", func() error { return run([]string{"-f", pkl, "--env-file", missing, "plan"}) })
	text := out
	if err != nil {
		text += err.Error()
	}
	if err == nil || errors.Is(err, errPlanHasChanges) || !strings.Contains(text, "DT_IMPORT_B") || strings.Contains(text, "hunter2-secret") {
		t.Fatalf("expected closed failure naming B without values, got err=%v out=%s", err, out)
	}
}
