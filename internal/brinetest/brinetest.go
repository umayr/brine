// Package brinetest makes the parts of a Brine that has nothing yet, for tests
// and the fixture programs.
package brinetest

import (
	"context"
	"path/filepath"

	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// Parts are what a Brine keeps in its data folder besides the stacks.
type Parts struct {
	Audit          *audit.Store
	Secrets        *secretfiles.Manager
	RegistryLogins *registrylogin.Store
	Destinations   *destinations.Store
	Repos          *repos.Service
	Catalogs       *catalog.Sources
	Agents         *agents.Server
	Groups         *groups.Service
	Runs           *runs.Service
	Moves          *moves.Service
	Versions       *history.History
}

// Open opens the parts in dir, and gives gr its credentials and settings there.
// The runs have no steps and the moves do no work.
func Open(dir string, stacks *store.FSStore, gr *git.Runner, on *deploys.Service) Parts {
	if gr.Credentials == nil {
		gr.Credentials = gitcred.Open(dir)
	}
	if gr.Settings == nil {
		gr.Settings = git.OpenSettings(dir)
	}
	versions := history.Open(context.Background(), dir, stacks, gr)
	return Parts{
		Audit:          audit.Open(filepath.Join(dir, "audit"), audit.DefaultMaxBytes),
		Secrets:        secretfiles.NewManager(secretfiles.NewStore(dir, stacks)),
		RegistryLogins: registrylogin.Open(dir),
		Destinations:   destinations.Open(dir),
		Repos:          repos.New(dir, stacks, gr, versions, on.Lock),
		Catalogs:       catalog.NewSources(dir, gr),
		Agents: &agents.Server{
			Service:  &agents.Service{Stacks: stacks, Drafts: drafts.Open(dir), Versions: versions, Deploy: func() *hostdeploy.Service { return on.Requests }, Host: on.Host, Variables: on.Variables},
			Settings: agents.SettingsStore{Dir: dir}, Version: func() string { return "test" },
		},
		Groups:   groups.Open(filepath.Join(dir, "groups.json"), groups.Stacks(stacks)),
		Runs:     runs.Open(filepath.Join(dir, "runs.json"), nil),
		Moves:    moves.Open(filepath.Join(dir, "moves"), nil),
		Versions: versions,
	}
}
