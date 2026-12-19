package dill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A new set in Dill's manifest needs a decoder test, or a reason not to have one.
func TestGoldenManifestSets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(goldens, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct{ Sets []struct{ Name string } }
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, set := range manifest.Sets {
		got = append(got, set.Name)
	}
	want := []string{"cli", "agent-capabilities", "agent-deploy", "agent-read", "prepared-update", "broker", "serve", "preflight", "operation"}
	if !slices.Equal(got, want) {
		t.Fatalf("golden sets = %v", got)
	}
}

// goldenRunner is a Runner whose Dill prints body and exits with exit.
func goldenRunner(t *testing.T, body []byte, exit int) *Runner {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "dill")
	output := binary + ".stdout"
	if err := os.WriteFile(output, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat '"+output+"'\nexit "+strconv.Itoa(exit)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(binary)
	r.Engine, r.Socket = "docker", "/tmp/never-contacted.sock"
	r.ResolveStack = func(string) (string, error) { return "synthetic", nil }
	return r
}

func goldenPlan(t *testing.T, name string, exit int) (*PlanResult, error) {
	t.Helper()
	return goldenRunner(t, goldenFiles(t, "cli")[name], exit).Plan(context.Background(), "/tmp/synthetic.pkl")
}

func TestGoldenCLI(t *testing.T) {
	ctx, path := context.Background(), "/tmp/synthetic.pkl"
	// Dill exits 1 for drift and evaluator or operational failures, 2 for invalid input.
	failures := map[string]int{"evaluator-failure": 1, "operational-failure": 1, "invalid-input": 2}
	for name, raw := range goldenFiles(t, "cli") {
		kind := strings.TrimSuffix(name, ".json")
		command, state, _ := strings.Cut(kind, "-")
		var reported struct{ Error string }
		_ = json.Unmarshal(raw, &reported)
		switch {
		case command == "plan" && failures[state] != 0:
			plan, err := goldenPlan(t, name, failures[state])
			var body struct{ Error string }
			_ = json.Unmarshal(raw, &body)
			if plan != nil || err == nil || !strings.Contains(err.Error(), strings.ReplaceAll(body.Error, `"`, `\"`)) {
				t.Error(name, "read as a plan", err)
			}
		case kind == "plan-unchanged":
			if plan, err := goldenPlan(t, name, 0); err != nil || plan.ChangeCount() != 0 {
				t.Error(name, plan, err)
			}
		case kind == "plan-changes":
			plan, err := goldenPlan(t, name, 1)
			if err != nil {
				t.Fatal(name, err)
			}
			hooks := []HookStep{{Phase: "beforeUp", Job: "migrate", Services: []string{"db"}}, {Phase: "beforeUp", Job: "seed", Services: []string{"db"}, Manual: true}}
			if !reflect.DeepEqual(plan.Volumes, []ResourceAction{{"app_data", "create managed"}}) ||
				!reflect.DeepEqual(plan.Networks, []ResourceAction{{"edge", "reuse external"}}) ||
				!reflect.DeepEqual(plan.Hooks, hooks) ||
				plan.Summary != (PlanSummary{Create: 1, Recreate: 1, Restart: 1, Remove: 1, Noop: 1}) ||
				plan.ChangeCount() != 5 { // hooks and reused resources do not count
				t.Errorf("%s = %+v", name, plan)
			}
		case command == "validate" && failures[state] != 0:
			// Dill's verdict is shown as Dill wrote it, not as program output.
			if err := goldenRunner(t, raw, failures[state]).Validate(ctx, path); err == nil || !strings.HasPrefix(err.Error(), reported.Error) || strings.Contains(err.Error(), "exit status") {
				t.Error(name, err)
			}
		case kind == "validate-valid":
			if err := goldenRunner(t, raw, 0).Validate(ctx, path); err != nil {
				t.Error(name, err)
			}
		case kind == "ps" || kind == "ps-empty":
			got, err := goldenRunner(t, raw, 0).PS(ctx, path)
			encoded, _ := json.Marshal(got)
			var want, kept any
			if err != nil || json.Unmarshal(raw, &want) != nil || json.Unmarshal(encoded, &kept) != nil || !reflect.DeepEqual(want, kept) {
				t.Error(name, "reported values changed", err)
			}
		default:
			t.Error(name, "has no contract: decode it here or say why Brine does not")
		}
	}
}

// The broker goldens read from `dill broker-local` and the wire decoders. Those
// served to the HTTPS broker client are decoded in internal/agentclient.
