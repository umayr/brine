package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
)

func TestFailureDiagnosticsInJSON(t *testing.T) {
	diag := []config.Diagnostic{{File: "compose.pkl", Line: 9, Message: "Expected value of type `Number`."}}
	evaluator := &config.EvaluatorError{Err: errors.New("pkl eval failed:\nx"), Diagnostics: diag}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"evaluator with locations", evaluator, true},
		{"evaluator without locations", &config.EvaluatorError{Err: errors.New("x")}, false},
		{"invalid input", &config.InvalidError{Err: errors.New("bad")}, false},
		{"operational", errors.New("boom"), false},
	}
	for _, c := range cases {
		for _, cmd := range []string{"validate", "plan", "diff"} {
			t.Run(c.name+"/"+cmd, func(t *testing.T) {
				withTestRuntime(t, newFakeEngine(), testConfig(), func() {
					old := configLoader
					configLoader = func(context.Context, string) (*config.DillConfig, error) { return nil, c.err }
					defer func() { configLoader = old }()
					run := runValidate
					if cmd != "validate" {
						run = func(ctx context.Context, o commandOptions, a []string) error {
							return runPlanNamed(ctx, o, a, cmd)
						}
					}
					stdout, _, err := captureCommand(t, "", func() error {
						return run(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, []string{"--format", "json"})
					})
					if err == nil {
						t.Fatal("want failure")
					}
					var got map[string]json.RawMessage
					if err := json.Unmarshal([]byte(stdout), &got); err != nil {
						t.Fatalf("%v: %q", err, stdout)
					}
					if _, ok := got["error"]; !ok {
						t.Fatalf("error missing: %s", stdout)
					}
					if _, ok := got["kind"]; !ok {
						t.Fatalf("kind missing: %s", stdout)
					}
					_, has := got["diagnostics"]
					if has != c.want {
						t.Fatalf("diagnostics present=%v want %v: %s", has, c.want, stdout)
					}
					if has {
						var list []config.Diagnostic
						if err := json.Unmarshal(got["diagnostics"], &list); err != nil || len(list) != 1 || list[0] != diag[0] {
							t.Fatalf("diagnostics %s", got["diagnostics"])
						}
					}
				})
			})
		}
	}
}

func TestOperationV1CarriesNoDiagnostics(t *testing.T) {
	evaluator := &config.EvaluatorError{Err: errors.New("EVALUATOR_SENTINEL"), Diagnostics: []config.Diagnostic{{File: "a.pkl", Line: 1, Message: "m"}}}
	withTestRuntime(t, newFakeEngine(), testConfig(), func() {
		old := configLoader
		configLoader = func(context.Context, string) (*config.DillConfig, error) { return nil, evaluator }
		defer func() { configLoader = old }()
		stdout, _, _ := captureCommand(t, "", func() error {
			return runValidate(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, []string{"--format", "operation-v1"})
		})
		if strings.Contains(stdout, "diagnostics") || strings.Contains(stdout, "EVALUATOR_SENTINEL") || strings.Contains(stdout, "a.pkl") {
			t.Fatalf("operation-v1 leaked evaluator detail: %s", stdout)
		}
	})
}

func TestStdinDiagnosticsUseConfiguredName(t *testing.T) {
	dir := t.TempDir()
	withTestRuntime(t, newFakeEngine(), testConfig(), func() {
		old := configLoader
		configLoader = func(_ context.Context, path string) (*config.DillConfig, error) {
			return nil, &config.EvaluatorError{Err: errors.New("x"), Diagnostics: []config.Diagnostic{
				{File: baseName(path), Line: 3, Message: "m"}, {File: "other.pkl", Line: 1, Message: "n"}}}
		}
		defer func() { configLoader = old }()
		stdout, _, _ := captureCommand(t, "x = 1\n", func() error {
			return runValidate(context.Background(), commandOptions{ConfigFile: dir + "/compose.pkl"}, []string{"--format", "json", "--stdin"})
		})
		if !strings.Contains(stdout, `"file":"compose.pkl"`) || strings.Contains(stdout, "dill-validate-") || !strings.Contains(stdout, `"file":"other.pkl"`) {
			t.Fatalf("stdin diagnostics: %s", stdout)
		}
	})
}

func baseName(p string) string { return p[strings.LastIndex(p, "/")+1:] }
