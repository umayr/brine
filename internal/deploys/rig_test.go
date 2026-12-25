package deploys

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// rig is a Service with a stack named web, one fake agent for this machine and
// for the paired host h1, and the results of checks for newer images.
type rig struct {
	*Service
	stacks *store.FSStore
	host   *hosttest.DeployHost
	checks string
	// deps is what the Service was made of, and records its records' folder.
	deps    Deps
	records string
}

func newRig(t *testing.T, with ...func(*Deps)) *rig {
	t.Helper()
	stacks := testutil.Stacks(t, "")
	testutil.Create(t, stacks, "web", "amends \"x\"\n")
	r := &rig{stacks: stacks, host: &hosttest.DeployHost{}, checks: filepath.Join(t.TempDir(), "checks.json"), records: t.TempDir()}
	where := &Hosts{Local: r.host, Paired: &hosttest.DeployDir{Host: r.host, Listed: []hosts.Host{{ID: "h1", Name: "edge", Connected: true}}}}
	d := Deps{Stacks: stacks, Requests: hosttest.Requests(nil, hostdeploy.NewStore(r.records)), Hosts: where, Git: git.New(), Checks: r.checks}
	d.Versions = history.Open(t.Context(), t.TempDir(), stacks, d.Git)
	for _, set := range with {
		set(&d)
	}
	r.deps = d
	s, err := New(d)
	testutil.OK(t, err)
	r.Service = s
	return r
}

func (r *rig) stack(t *testing.T) *store.Stack {
	t.Helper()
	st, err := r.stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// recipe is what the stack's recipe holds now.
func (r *rig) recipe(t *testing.T) string {
	t.Helper()
	text, err := r.stacks.ReadFile("web", "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// deploy deploys the stack once.
func (r *rig) deploy(t *testing.T) {
	t.Helper()
	if out, err := r.Run(t.Context(), "web", "admin", hostdeploy.ActionUp, "", nil); err != nil || !out.Record.Succeeded() {
		t.Fatal(out.Record, err)
	}
}

func (r *rig) check(t *testing.T) {
	t.Helper()
	testutil.OK(t, r.CheckUpdates(t.Context(), r.stack(t)))
}

// saved is how many requests the stack has.
func (r *rig) saved(t *testing.T) int {
	t.Helper()
	all, err := r.Requests.Store.List("web")
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

// pair has the stack deploy to h1, where it already ran.
func (r *rig) pair(t *testing.T) {
	t.Helper()
	ran := hosttest.Record("h1", "up", "succeeded", "workspace", "", 0, "")
	ran.Stack, ran.CreatedAt = "web", time.Now()
	testutil.OK(t, errors.Join(r.stacks.SetHost("web", "h1"), r.Requests.Store.Save(ran)))
}

// gitRepo gives the rig the Git stack "g" of hosttest.GitStack.
func (r *rig) gitRepo(t *testing.T) (push func(body string)) {
	t.Helper()
	// A new stack rolls back, so the agent must be able to.
	if r.host.Actions == nil {
		r.host.Actions = []string{"up", "recover"}
	}
	return hosttest.GitStack(t, r.stacks)
}
