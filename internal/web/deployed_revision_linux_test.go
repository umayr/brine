//go:build linux

package web

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

// runnerLedger is a real attempt ledger holding what today's runner wrote: a
// deploy of rev that returned without an error, finished ago before now.
func runnerLedger(t *testing.T, st *store.Stack, rev string, ago time.Duration) *localattempts.Store {
	t.Helper()
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME not set")
	}
	dir, err := os.MkdirTemp(home, ".localattempts-web-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := localattempts.Initialize(dir); err != nil {
		t.Fatal(err)
	}
	ledger, err := localattempts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	at := time.Now().UTC().Add(-ago)
	id, err := ledger.Begin(localattempts.Input{
		Stack: st.Name, Actor: "operator", Source: "workspace", Action: "deploy",
		TargetDigest: strings.Repeat("a", 64), SourceRevision: rev, RegisteredAt: st.CreatedAt, SourceUpdatedAt: at,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Finish(id, localattempts.ReturnedOK, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return ledger
}

// A ledger written by today's runner still counts after local stacks deploy
// through Brine's own agent, ordered by time with the new deploy records.
func TestRunnerLedgerStillCountsBesideAgentRecords(t *testing.T) {
	st := &store.Stack{Name: "demo", CreatedAt: time.Now().UTC().Add(-24 * time.Hour)}
	ledger := runnerLedger(t, st, revID(2), 2*time.Hour)

	h, _ := hostDeployedHandler(t, newFakeSource(3, false), ledger)
	h.EnableLocalDeploys()
	if got := h.deployedRevision(context.Background(), st); got.Label != "deployed r2" || got.Ahead != "r3 not deployed" {
		t.Fatalf("the runner's deploy alone: %+v", got)
	}
	h, _ = hostDeployedHandler(t, newFakeSource(3, false), ledger, hostRecord(hostdeploy.LocalHost, "up", "succeeded", "workspace", revID(3), time.Hour, ""))
	h.EnableLocalDeploys()
	if got := h.deployedRevision(context.Background(), st); got.Label != "deployed r3" || got.Ahead != "" {
		t.Fatalf("a later deploy through the agent: %+v", got)
	}
	h, _ = hostDeployedHandler(t, newFakeSource(3, false), ledger, hostRecord(hostdeploy.LocalHost, "up", "unknown", "workspace", revID(3), 3*time.Hour, ""))
	h.EnableLocalDeploys()
	if got := h.deployedRevision(context.Background(), st); got.Label != "deployed r2" {
		t.Fatalf("an older unknown is settled by the runner's later success: %+v", got)
	}
}
