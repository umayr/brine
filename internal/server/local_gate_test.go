package server

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// The deploy service's gate for Brine's own host is the runner's legacy gate,
// asked about the stack's own file and read when it is called, so the broker's
// part added at Run is included. Missing wiring refuses.
func TestLocalGateIsTheRunnersLegacyGate(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create("demo", "x")
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New("")
	s := New(cfg, agent.NewLocalAgent(nil, runner), st, nil, nil, nil)
	gate := s.hostDeploys().LocalGate
	if gate == nil {
		t.Fatal("no gate")
	}
	// Without the runner's gate nothing on this machine is admitted.
	if err := gate(context.Background(), "demo"); !errors.Is(err, errNoLegacyGate) {
		t.Fatalf("no legacy gate configured: %v", err)
	}
	if err := New(cfg, nil, st, nil, nil, nil).localGate(context.Background(), "demo"); !errors.Is(err, errNoLegacyGate) {
		t.Fatalf("no agent: %v", err)
	}
	if err := New(cfg, agent.NewLocalAgent(nil, nil), st, nil, nil, nil).localGate(context.Background(), "demo"); !errors.Is(err, errNoLegacyGate) {
		t.Fatalf("no runner: %v", err)
	}
	asked := ""
	runner.BeforeLegacyAction = func(_ context.Context, path string) error {
		asked = path
		return dill.ErrSecretUnavailable
	}
	if err := gate(context.Background(), "demo"); !errors.Is(err, dill.ErrSecretUnavailable) || asked != stack.PklPath {
		t.Fatalf("gate: %v, asked about %q", err, asked)
	}
	if err := gate(context.Background(), "missing"); err == nil {
		t.Fatal("a stack that cannot be read was admitted")
	}
}
