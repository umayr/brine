package deploys

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

type namedClient struct {
	agentapi.HostServiceClient
	name string
}

type pairedOnly struct{ hosts.Directory }

func (pairedOnly) Client(id string) (agentapi.HostServiceClient, error) {
	return namedClient{name: id}, nil
}

// Hosts answers local with Brine's own agent and every other ID
// through the paired hosts, and says not connected for whichever is missing.
func TestHostsRoutesLocalAndPairedHosts(t *testing.T) {
	d := &Hosts{}
	for _, id := range []string{hostdeploy.LocalHost, "h1"} {
		if _, err := d.Client(id); !errors.Is(err, hosts.ErrNotConnected) {
			t.Fatalf("%s with nothing enabled: %v", id, err)
		}
	}
	d.Local = namedClient{name: "own"}
	if c, err := d.Client(hostdeploy.LocalHost); err != nil || c.(namedClient).name != "own" {
		t.Fatalf("local: %v %v", c, err)
	}
	if _, err := d.Client("h1"); !errors.Is(err, hosts.ErrNotConnected) {
		t.Fatalf("a paired host without hosts: %v", err)
	}
	d.Paired = pairedOnly{}
	if c, err := d.Client("h1"); err != nil || c.(namedClient).name != "h1" {
		t.Fatalf("paired: %v %v", c, err)
	}
	if c, _ := d.Client(hostdeploy.LocalHost); c.(namedClient).name != "own" {
		t.Fatal("local went to the paired hosts")
	}
}

// A Service without what it must have is refused, by name, when it is made.
func TestNewRefusesWhatMustNotBeMissing(t *testing.T) {
	stacks, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	requests := hosttest.Requests(nil, hostdeploy.NewStore(t.TempDir()))
	for missing, d := range map[string]Deps{
		"stacks": {Requests: requests, Hosts: &Hosts{}},
		"Store":  {Stacks: stacks, Hosts: &Hosts{}},
		"hosts":  {Stacks: stacks, Requests: requests},
	} {
		if s, err := New(d); s != nil || err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("without %s: %v %v", missing, s, err)
		}
	}
	if _, err := New(Deps{Stacks: stacks, Requests: requests, Hosts: &Hosts{}}); err != nil {
		t.Fatal(err)
	}
}
