package web

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/webhooks"
)

// Deps is what the pages are made of. New refuses it without what the first part
// names; the rest is off where it is not given.
type Deps struct {
	// StackJobs answers the Jobs tab of a stack in place of its host, as the
	// test server does. Without it, the hosts of Deploys answer.
	StackJobs      StackJobs
	Agent          agent.Agent
	Stacks         *store.FSStore
	Recipes        store.RecipeStore
	Git            *git.Runner
	Auth           *auth.Authenticator
	Audit          *audit.Store
	Deploys        *deploys.Service
	Secrets        *secretfiles.Manager
	RegistryLogins *registrylogin.Store
	Destinations   *destinations.Store
	Repos          *repos.Service
	Catalogs       *catalog.Sources
	Agents         *agents.Server
	Groups         *groups.Service
	Routines       *routines.Service
	Moves          *moves.Service
	// EngineAddress is where Brine reaches its own machine's engine.
	EngineAddress string
	// RepositoryMoved is told of each stack a sync moved, so that its auto-deploy
	// need not wait for its next pass.
	RepositoryMoved func(store.StackID)
	// DataDir has the settings that only the pages read and write.
	DataDir string

	Engine        string
	Timeouts      httpx.Timeouts
	DeployTimeout time.Duration
	// Dev reads templates and static files from the source tree.
	Dev bool
	// LocalData is the folder in which Brine's own agent keeps each stack's
	// bind-mounted files and the data its containers write there, so that the
	// stack page can name it. Deleting a stack never removes it.
	LocalData string

	// Paired are the paired hosts, and Pairing adds and removes them.
	Paired  hosts.Directory
	Pairing hosts.Pairing
	// PairingOff says why no host can be paired or edited, one sentence that the
	// Hosts page shows. LoopbackOnly says Brine listens on this computer only.
	PairingOff   string
	LoopbackOnly bool
	Console      *Console
	Webhooks     *webhooks.Service
	// WebhooksFailed says the store of webhooks, alerts and schedules is there and
	// could not be opened.
	WebhooksFailed bool
	Triggers       webhooks.TriggerDispatcher // with Webhooks
	Backup         BackupControl
	// History is what the host pages chart over time.
	History metricshistory.History
	// Fleet reads this machine and the hosts of Paired, and keeps what it read.
	// It is the one the API reads through too. New sets its Here.
	Fleet *fleet.Fleet
	// Versions keeps the versions of workspace stacks' files.
	Versions *history.History
	// Metrics serves the Prometheus page.
	Metrics bool
	// Switches say which of Webhooks, History, Backup, Metrics and Console.Local
	// are on now, and Settings saves them. Nil is all that is given.
	Switches *switches.Switches
	// Hidden are the messages of Needs attention that are hidden; nil hides none
	// and takes none.
	Hidden *hidden.Store
	// File is what the settings file names; nil is none. Started is what
	// Brine's options have of the settings, for an export.
	File    *settingsfile.File
	Started settingsfile.File
}

// Handler answers the pages. Each area of them has a type of its own, with its
// routes, its data and what only it keeps, and shares what Handler itself has.
type Handler struct {
	Deps
	devFS fs.FS
	fleet *hostsAccess // nil without paired hosts
	// engines reads this machine and the paired hosts, and keeps what it read.
	engines *fleet.Fleet
	// localCache reuses a description of Brine's own machine for a moment.
	localCache localHostCache
	// machine is the engine's own name, when Brine's agent does not run.
	machine machineCache
	ownName ownName
	// naming is held while a host is renamed.
	naming sync.Mutex

	home         *homePages
	activity     *activityPages
	stacks       *stackPages
	editor       *editorPages
	deploys      *deployPages
	moves        *movePages
	updates      *updatePages
	backups      *backupPages
	jobs         *jobPages
	secrets      *secretPages
	groups       *groupPages
	routines     *routinePages
	maintenance  *maintenancePages
	repositories *repositoryPages
	catalog      *catalogPages
	bring        *bringPages
	hosts        *hostPages
	containers   *containerPages
	logs         *logPages
	console      *consolePages
	objects      *objectPages
	files        *filePages
	settings     *settingsPages
	accounts     *accountPages
	metrics      *metricPages
	versions     *versionPages
	clones       *clonePages
}

// New returns a Handler, or an error that names what d must have and has not.
func New(d Deps) (*Handler, error) {
	for _, need := range []struct {
		what    string
		missing bool
	}{
		{"Agent", d.Agent == nil}, {"Stacks", d.Stacks == nil}, {"Recipes", d.Recipes == nil}, {"Git", d.Git == nil}, {"Auth", d.Auth == nil},
		{"Audit", d.Audit == nil}, {"Deploys", d.Deploys == nil}, {"Secrets", d.Secrets == nil}, {"RegistryLogins", d.RegistryLogins == nil},
		{"Destinations", d.Destinations == nil}, {"Repos", d.Repos == nil}, {"Catalogs", d.Catalogs == nil}, {"Agents", d.Agents == nil},
		{"Groups", d.Groups == nil}, {"Versions", d.Versions == nil}, {"Routines", d.Routines == nil}, {"Moves", d.Moves == nil}, {"RepositoryMoved", d.RepositoryMoved == nil}, {"DataDir", d.DataDir == ""}, {"Fleet", d.Fleet == nil},
	} {
		if need.missing {
			return nil, errors.New("the pages need " + need.what)
		}
	}
	if d.File == nil {
		d.File = &settingsfile.File{}
	}
	h := &Handler{Deps: d, devFS: os.DirFS("internal/web")}
	h.ownName.path = filepath.Join(d.DataDir, "host-name.json")
	h.home, h.activity, h.stacks, h.editor = &homePages{h}, &activityPages{h}, &stackPages{Handler: h}, &editorPages{Handler: h}
	h.deploys, h.moves, h.updates, h.backups = &deployPages{h}, &movePages{h}, &updatePages{h}, &backupPages{Handler: h}
	h.secrets, h.groups, h.repositories = &secretPages{h}, &groupPages{Handler: h}, &repositoryPages{h}
	h.routines = &routinePages{h}
	h.maintenance = &maintenancePages{h}
	h.catalog, h.bring = &catalogPages{h}, &bringPages{h, filepath.Join(d.DataDir, "brought-in.json")}
	h.hosts, h.containers, h.logs, h.console = &hostPages{Handler: h}, &containerPages{h}, &logPages{Handler: h}, &consolePages{Handler: h}
	h.objects, h.files = &objectPages{h, filepath.Join(d.DataDir, "network-range.json")}, &filePages{h, &hostdeploy.FileSettingsStore{Dir: d.DataDir}}
	h.settings, h.accounts, h.metrics, h.versions = &settingsPages{h}, &accountPages{h}, &metricPages{Handler: h}, &versionPages{h}
	h.jobs = &jobPages{h}
	h.clones = newClonePages(h)
	if h.StackJobs == nil && h.Deploys != nil {
		h.StackJobs = deployedJobs{h}
	}
	h.engines = h.readsHere(d.Fleet)
	if d.Paired != nil && d.Pairing != nil {
		h.fleet = h.hosts.hostsAccessTo(d.Paired, d.Pairing)
	}
	if d.Console != nil && d.Auth.Enabled() {
		h.console.local = newLocalConsole(*d.Console, d.Agent.Engine())
		h.console.local.switches = d.Switches
	}
	return h, nil
}

// noWebhooks says why there is no store of webhooks, alerts and schedules.
func (h *Handler) noWebhooks() string {
	if h.WebhooksFailed {
		return "Its storage could not be opened when Brine started. Brine's log says why."
	}
	return "This needs sign-in, which Brine was started without."
}

// history and backup are what is given of each while it is on, and nil while it
// is off.
func (h *Handler) history() metricshistory.History {
	if !h.Switches.On(switches.MetricsHistory) {
		return nil
	}
	return h.History
}

func (h *Handler) backup() BackupControl {
	if !h.Switches.On(switches.Backup) {
		return nil
	}
	return h.Backup
}

func (h *Handler) metricsOn() bool { return h.Metrics && h.Switches.On(switches.Metrics) }

// ParseTemplates parses the page templates, which the first page does otherwise.
func ParseTemplates() error {
	_, err := parseTemplates()
	return err
}

// templates returns the page templates, which dev mode reads again every time.
func (h *Handler) templates() (templateSet, error) {
	if h.Dev {
		return parseTemplatesFS(h.devFS)
	}
	return parseTemplates()
}
