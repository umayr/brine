package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// whole is an API of d, with a harmless one of whatever d leaves out.
func whole(t testing.TB, d Deps) *API {
	t.Helper()
	var err error
	if d.Stacks == nil {
		if d.Stacks, err = testutil.NewFSStore(t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	d.Agent = hosttest.Local(t, d.Agent, d.Stacks, t.TempDir())
	if d.Fleet == nil {
		d.Fleet = testFleet(d)
	}
	if d.Recipes == nil {
		if d.Recipes, err = store.NewFSRecipeStore(t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	if d.Git == nil {
		d.Git = git.New()
	}
	d.Versions = history.Open(t.Context(), t.TempDir(), d.Stacks, d.Git)
	if d.Deploys == nil {
		d.Deploys = newDeployRig(t, d.Stacks).service
	}
	if d.Words == nil {
		d.Words = func(context.Context, store.StackID, error) string { return "" }
	}
	d.DataUnknownNote = func(store.StackID) string { return "" }
	d.Attention = func(*http.Request) findings.Answer { return findings.Answer{} }
	if d.Disk == nil {
		d.Disk = noDisk{}
	}
	if d.Agents == nil {
		d.Agents = &hosttest.DeployDir{}
	}
	nothing := func(context.Context, *store.Stack) error { return nil }
	d.Fetch, d.RemoveSecretFiles, d.OnDeleted = func(context.Context, string) error { return nil }, nothing, nothing
	d.Marked = func(_ string, _ []*store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo { return list }
	a, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// testFleet reads this machine from d's agent, as the pages set it up to.
func testFleet(d Deps) *fleet.Fleet {
	f := fleet.New(d.Paired)
	f.Here = &fleet.Here{ID: hostdeploy.LocalHost, Engine: d.Agent.Engine, EngineID: func() string { return "" }, Timeout: 15 * time.Second}
	return f
}

// noDisk has no image to remove.
type noDisk struct{ diskUsage }

type diskUsage = DiskUsage

func (noDisk) StackDeleted(store.StackID) error           { return nil }
func (noDisk) UnreadableStackDeleted(store.StackID) error { return nil }

// mount serves whole on r.
func mount(t testing.TB, r chi.Router, d Deps) *API {
	t.Helper()
	a := whole(t, d)
	a.Mount(r)
	return a
}
