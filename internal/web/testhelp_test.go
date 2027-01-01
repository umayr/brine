package web

import (
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// newHandler is a Handler of d, with an empty one of whatever d leaves out. It
// has no paired host, and nothing on this machine deploys.
func newHandler(t testing.TB, d Deps) *Handler {
	t.Helper()
	fail := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	var err error
	if d.Stacks == nil {
		d.Stacks, err = testutil.NewFSStore(t.TempDir())
		fail(err)
	}
	if d.Recipes == nil {
		d.Recipes = testutil.Recipes(t, "")
	}
	if d.Auth == nil {
		d.Auth, err = auth.New(auth.Config{NoAuth: true})
		fail(err)
	}
	if d.DataDir == "" {
		d.DataDir = t.TempDir()
	}
	if d.Git == nil {
		d.Git = git.Open(d.DataDir)
	}
	d.Agent = hosttest.Local(t, d.Agent, d.Stacks, d.DataDir)
	if d.Fleet == nil {
		d.Fleet = fleet.New(d.Paired)
	}
	if d.Deploys == nil {
		requests := hosttest.Requests(nil, hostdeploy.NewStore(filepath.Join(d.DataDir, "host-deploys")))
		d.Deploys, err = deploys.New(deploys.Deps{Stacks: d.Stacks, Hosts: &deploys.Hosts{}, Requests: requests, Dill: d.Agent.Dill(), Git: d.Git, Engine: d.Engine, Timeout: d.DeployTimeout})
		fail(err)
	}
	p := brinetest.Open(d.DataDir, d.Stacks, d.Git, d.Deploys)
	if d.Audit == nil {
		d.Audit = p.Audit
	}
	d.Secrets, d.RegistryLogins, d.Destinations, d.Repos, d.Catalogs = p.Secrets, p.RegistryLogins, p.Destinations, p.Repos, p.Catalogs
	d.Agents, d.Groups, d.Runs, d.Moves, d.Versions, d.RepositoryMoved = p.Agents, p.Groups, p.Runs, p.Moves, p.Versions, func(store.StackID) {}
	if d.Routines == nil {
		d.Routines = p.Routines
	}
	h, err := New(d)
	fail(err)
	p.Names.Names = h
	return h
}

// newHostsAccess gives h the paired hosts of dir, read by a fleet of their own.
func (h *hostPages) newHostsAccess(dir hosts.Directory, pairing hosts.Pairing) *hostsAccess {
	h.engines = h.readsHere(fleet.New(dir))
	return h.hostsAccessTo(dir, pairing)
}

// useStacks gives h another folder of stacks, and the variables of those.
func useStacks(t testing.TB, h *Handler, st *store.FSStore) {
	t.Helper()
	h.Stacks, h.Agent = st, hosttest.Local(t, agent.NewLocalAgent(h.Agent.Engine(), nil), st, t.TempDir())
	h.Versions = history.Open(t.Context(), t.TempDir(), st, h.Git)
}
