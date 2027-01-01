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
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/routines"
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
	Routines       *routines.Service
	Moves          *moves.Service
	Versions       *history.History
	// Names is to be given the handler once it is made: the parts name stacks by
	// their hosts.
	Names *Later
}

// Later is the hosts' names of what is made after the parts that ask for them.
// Until Names is set, hosts go by their IDs.
type Later struct{ Names hosts.Names }

func (l *Later) HostName(id string) string {
	if l.Names == nil {
		return id
	}
	return l.Names.HostName(id)
}

func (l *Later) HostNamed(ctx context.Context, name string) (string, bool) {
	if l.Names == nil {
		return "", false
	}
	return l.Names.HostNamed(ctx, name)
}

// Open opens the parts in dir. The runs have no steps and the moves do no work.
func Open(dir string, stacks *store.FSStore, gr *git.Runner, on *deploys.Service) Parts {
	versions := history.Open(context.Background(), dir, stacks, gr)
	names := &Later{}
	return Parts{
		Names:          names,
		Audit:          audit.Open(filepath.Join(dir, "audit"), audit.DefaultMaxBytes),
		Secrets:        secretfiles.NewManager(secretfiles.NewStore(dir, stacks)),
		RegistryLogins: registrylogin.Open(dir),
		Destinations:   destinations.Open(dir),
		Repos:          repos.New(dir, stacks, gr, versions, on.Lock),
		Catalogs:       catalog.NewSources(dir, gr),
		Agents: &agents.Server{
			Service:  &agents.Service{Stacks: stacks, Names: names, Drafts: drafts.Open(dir), Versions: versions, Deploy: func() *hostdeploy.Service { return on.Requests }, Host: on.Host, Variables: on.Variables},
			Settings: agents.SettingsStore{Dir: dir}, Version: func() string { return "test" },
		},
		Groups:   groups.Open(filepath.Join(dir, "groups.json"), groups.Stacks(stacks, names)),
		Runs:     runs.Open(filepath.Join(dir, "runs.json"), nil),
		Routines: routines.Open(filepath.Join(dir, "routines.json"), nil),
		Moves:    moves.Open(filepath.Join(dir, "moves"), nil),
		Versions: versions,
	}
}
