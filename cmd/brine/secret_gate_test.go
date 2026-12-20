package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/store"
)

type gateEngine struct {
	engine.Engine
	containers []engine.ContainerInfo
	listErr    error
}

func (e gateEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return e.containers, e.listErr
}
func (e gateEngine) InspectContainer(_ context.Context, id string) (*engine.ContainerInfo, error) {
	for _, c := range e.containers {
		if c.ID == id {
			return &c, nil
		}
	}
	return nil, os.ErrNotExist
}

// A container with Dill's secret-enabled label refuses the stack at the gate.
// The deploy service asks it only before a deploy, start, restart or
// teardown, so stop and down stay possible.
func TestLegacySecretGateRefusesSecretEnabledContainers(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "x")
	if err != nil {
		t.Fatal(err)
	}
	e := gateEngine{containers: []engine.ContainerInfo{{ID: "id", Stack: "demo", Labels: map[string]string{"dill.stack": "demo", "dill.service": "web", "dill.managed": "true", "dill.secret-enabled": "true"}}}}
	if err := legacySecretGate(st, e, nil)(context.Background(), stack.PklPath); !errors.Is(err, dill.ErrSecretUnavailable) {
		t.Fatalf("secret downgrade permitted: %v", err)
	}
}

func TestSecretRecordDeniesDowngradeAfterConfigurationRemoval(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".brine-record-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	data := filepath.Join(dir, "data")
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "x")
	if err != nil {
		t.Fatal(err)
	}
	state, err := openSecretState(data, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = state.MarkSecretEnabled(secretbindings.DeploymentID("demo")); err != nil {
		t.Fatal(err)
	}
	state.Close()
	restored, err := openSecretState(data, false)
	if err != nil || restored == nil {
		t.Fatalf("state unavailable: %v", err)
	}
	defer restored.Close()
	gate := legacySecretGate(st, gateEngine{}, restored)
	if err = gate(context.Background(), stack.PklPath); err == nil {
		t.Fatal("secret record permitted legacy downgrade")
	}
	r := dill.New()
	r.ResolveStack = stackPathResolver(st)
	r.BeforeLegacyValidate = legacySecretRecordGate(st, restored)
	if err := r.Validate(context.Background(), stack.PklPath); !errors.Is(err, dill.ErrSecretUnavailable) {
		t.Fatalf("validate: %v", err)
	}
	ordinary, err := st.Create("ordinary", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := gate(context.Background(), ordinary.PklPath); err != nil {
		t.Fatalf("ordinary stack refused: %v", err)
	}
	if err := r.BeforeLegacyValidate(context.Background(), ordinary.PklPath); err != nil {
		t.Fatalf("ordinary validate refused: %v", err)
	}
	if enabled, err := restored.SecretEnabled(secretbindings.DeploymentID("demo")); err != nil || !enabled {
		t.Fatalf("secret classification changed: enabled=%v err=%v", enabled, err)
	}
}

func TestUnknownContainerHistoryDeniesLegacyExecution(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []engine.ContainerInfo{
		{ID: "missing-labels", Stack: "demo"},
		{ID: "unknown-secret-label", Stack: "demo", Labels: map[string]string{"dill.stack": "demo", "dill.service": "web", "dill.managed": "true", "dill.secret-enabled": "false"}},
		{Stack: "demo"},
	} {
		gate := legacySecretGate(st, gateEngine{containers: []engine.ContainerInfo{c}}, nil)
		if err := gate(context.Background(), stack.PklPath); !errors.Is(err, dill.ErrSecretUnavailable) {
			t.Fatalf("unknown history %+v: %v", c, err)
		}
		name := "ordinary-" + c.ID
		if c.ID == "" {
			name = "ordinary-empty"
		}
		ordinary, err := st.Create(name, "x")
		if err != nil {
			t.Fatal(err)
		}
		if err := gate(context.Background(), ordinary.PklPath); err != nil {
			t.Fatalf("ordinary stack refused: %v", err)
		}
	}
}

// The gate says which of its causes applies, in fixed words, so the stack page
// can tell a retired record from a labelled or unknown container; it is still
// dill.ErrSecretUnavailable to the runner.
func TestLegacySecretGateSaysWhichCauseApplies(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(home, ".brine-cause-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	data := filepath.Join(dir, "data")
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"recorded", "labelled", "stray"} {
		if _, err := st.Create(name, "x"); err != nil {
			t.Fatal(err)
		}
	}
	state, err := openSecretState(data, true)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err = state.MarkSecretEnabled(secretbindings.DeploymentID("recorded")); err != nil {
		t.Fatal(err)
	}
	eng := gateEngine{containers: []engine.ContainerInfo{
		{ID: "l1", Name: "/labelled_web", Stack: "labelled", Labels: map[string]string{"dill.stack": "labelled", "dill.service": "web", "dill.managed": "true", "dill.secret-enabled": "SECRET-VALUE"}},
		{ID: "s1", Name: "/stray_web", Stack: "stray", Labels: map[string]string{"dill.stack": "stray"}},
	}}
	gate := legacySecretGate(st, eng, state)
	for name, want := range map[string]string{
		"recorded": "Brine's retired strict-secret state still records it as secret-enabled, even if it has no containers",
		"labelled": "its container labelled_web carries dill.secret-enabled",
		"stray":    "its container stray_web is not labelled as one of its Dill services, so its secret history is unknown",
	} {
		stack, _ := st.Get(name)
		err := gate(context.Background(), stack.PklPath)
		var c interface{ LegacyCause() string }
		if !errors.Is(err, dill.ErrSecretUnavailable) || !errors.As(err, &c) || c.LegacyCause() != want {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRET-VALUE") {
			t.Errorf("%s: a label's value in %v", name, err)
		}
		// Only the record and the labels may be overridden by a reviewed removal
		// that acknowledges them; an unknown container may not.
		var a interface{ AcknowledgesBrokerRemoval() bool }
		if !errors.As(err, &a) || a.AcknowledgesBrokerRemoval() != (name != "stray") {
			t.Errorf("%s: acknowledgeable = %v", name, a != nil && a.AcknowledgesBrokerRemoval())
		}
	}
	// An overridable cause never hides one that is not: the gate looks at every
	// container before it answers.
	mixed := func(e gateEngine) error {
		return legacySecretGate(st, e, state)(context.Background(), mustStack(t, st, "mixed").PklPath)
	}
	labelled := engine.ContainerInfo{ID: "m1", Name: "/mixed_web", Stack: "mixed", Labels: map[string]string{"dill.stack": "mixed", "dill.service": "web", "dill.managed": "true", "dill.secret-enabled": "1"}}
	stray := engine.ContainerInfo{ID: "m2", Name: "/mixed_old", Stack: "mixed", Labels: map[string]string{"dill.stack": "mixed"}}
	if _, err := st.Create("mixed", "x"); err != nil {
		t.Fatal(err)
	}
	for name, probe := range map[string]struct {
		record bool
		eng    gateEngine
		cause  string
	}{
		"labelled then unmanaged": {false, gateEngine{containers: []engine.ContainerInfo{labelled, stray}}, "its container mixed_old is not labelled"},
		"unmanaged then labelled": {false, gateEngine{containers: []engine.ContainerInfo{stray, labelled}}, "its container mixed_old is not labelled"},
		"record, then unmanaged":  {true, gateEngine{containers: []engine.ContainerInfo{stray}}, "its container mixed_old is not labelled"},
		"record, unlistable":      {true, gateEngine{listErr: errors.New("no engine")}, "its containers cannot be listed"},
	} {
		if probe.record {
			if err := state.MarkSecretEnabled(secretbindings.DeploymentID("mixed")); err != nil {
				t.Fatal(err)
			}
		}
		got := mixed(probe.eng)
		var a interface{ AcknowledgesBrokerRemoval() bool }
		var c interface{ LegacyCause() string }
		if !errors.As(got, &a) || !errors.As(got, &c) || a.AcknowledgesBrokerRemoval() || !strings.Contains(c.LegacyCause(), probe.cause) {
			t.Errorf("%s: %v", name, got)
		}
	}
	// With the record marked, labelled containers alone are still overridable.
	got := mixed(gateEngine{containers: []engine.ContainerInfo{labelled}})
	var a interface{ AcknowledgesBrokerRemoval() bool }
	if !errors.As(got, &a) || !a.AcknowledgesBrokerRemoval() {
		t.Errorf("record and labels only: %v", got)
	}
	// What cannot be read or listed is never overridable.
	for name, refusal := range map[string]error{
		"unlistable": legacySecretGate(st, gateEngine{listErr: errors.New("no engine")}, state)(context.Background(), mustStack(t, st, "stray").PklPath),
		"unmatched":  legacySecretGate(st, eng, state)(context.Background(), filepath.Join(dir, "not-a-stack.pkl")),
	} {
		var a interface{ AcknowledgesBrokerRemoval() bool }
		if refusal == nil || !errors.As(refusal, &a) || a.AcknowledgesBrokerRemoval() {
			t.Errorf("%s: %v", name, refusal)
		}
	}
}

func mustStack(t *testing.T, st *store.FSStore, name string) *store.Stack {
	t.Helper()
	stack, err := st.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return stack
}
