package server

import (
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/localattempts"
)

type ledgerRows []localattempts.Record

func (l ledgerRows) List(stack string, _ time.Time) ([]localattempts.Record, error) {
	var out []localattempts.Record
	for _, r := range l {
		if r.Input.Stack == stack {
			out = append(out, r)
		}
	}
	return out, nil
}

type unreadableLedger struct{}

func (unreadableLedger) List(string, time.Time) ([]localattempts.Record, error) {
	return nil, errors.New("unreadable")
}

// A deploy the dill program ran, and that may have changed something, makes a
// local stack Brine's; a restart, a deploy that reported no effects, another
// stack's deploy and an unreadable history do not.
func TestRunnerDeployedReadsTheLocalAttemptHistory(t *testing.T) {
	s, _, _, _ := dispatcherServer(t)
	deployed := func() bool {
		t.Helper()
		ok, err := s.runnerDeployed("example")
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if deployed() {
		t.Fatal("deployed with no history at all")
	}
	row := func(stack, action string, op *localattempts.Operation) localattempts.Record {
		return localattempts.Record{Input: localattempts.Input{Stack: stack, Action: action}, Operation: op}
	}
	s.web.EnableLocalAttemptHistory(ledgerRows{
		row("example", "restart", nil),
		row("example", "deploy", &localattempts.Operation{Outcome: "failed", Effects: "none"}),
		row("other", "deploy", nil),
	})
	if deployed() {
		t.Fatal("deployed from a restart, an effect-free deploy or another stack's deploy")
	}
	for _, op := range []*localattempts.Operation{nil, {Outcome: "unknown", Effects: "unknown"}, {Outcome: "succeeded", Effects: "complete"}} {
		s.web.EnableLocalAttemptHistory(ledgerRows{row("example", "deploy", op)})
		if !deployed() {
			t.Fatalf("not deployed after a deploy that reported %+v", op)
		}
	}
	s.web.EnableLocalAttemptHistory(unreadableLedger{})
	if deployed() {
		t.Fatal("an unreadable history counted as a deploy")
	}
	if ok, err := s.runnerDeployed("missing"); ok || err != nil {
		t.Fatalf("a stack that does not exist: %v %v", ok, err)
	}
}

type namedClient struct {
	agentapi.HostServiceClient
	name string
}

type pairedOnly struct{ hosts.Directory }

func (pairedOnly) Client(id string) (agentapi.HostServiceClient, error) {
	return namedClient{name: id}, nil
}

// The deploy directory answers local with Brine's own agent and every other ID
// through the paired hosts, and says not connected for whichever is missing.
func TestDeployDirectoryRoutesLocalAndPairedHosts(t *testing.T) {
	d := &deployDirectory{}
	for _, id := range []string{hostdeploy.LocalHost, "h1"} {
		if _, err := d.Client(id); !errors.Is(err, hosts.ErrNotConnected) {
			t.Fatalf("%s with nothing enabled: %v", id, err)
		}
	}
	d.local = namedClient{name: "own"}
	if c, err := d.Client(hostdeploy.LocalHost); err != nil || c.(namedClient).name != "own" {
		t.Fatalf("local: %v %v", c, err)
	}
	if _, err := d.Client("h1"); !errors.Is(err, hosts.ErrNotConnected) {
		t.Fatalf("a paired host without hosts: %v", err)
	}
	d.paired = pairedOnly{}
	if c, err := d.Client("h1"); err != nil || c.(namedClient).name != "h1" {
		t.Fatalf("paired: %v %v", c, err)
	}
	if c, _ := d.Client(hostdeploy.LocalHost); c.(namedClient).name != "own" {
		t.Fatal("local went to the paired hosts")
	}
}

// Brine's own agent and paired hosts share one deploy service, in either order.
func TestLocalAgentAndHostsShareOneDeployService(t *testing.T) {
	s, _, _, _ := dispatcherServer(t)
	s.EnableLocalAgent(namedClient{name: "own"})
	first := s.hostDeploys()
	if first.LocalDeployed == nil {
		t.Fatal("the local hook is not set")
	}
	s.deployDirectory().paired = pairedOnly{}
	if s.hostDeploys() != first || first.Dir != s.deployDirectory() {
		t.Fatal("a second deploy service")
	}
}
