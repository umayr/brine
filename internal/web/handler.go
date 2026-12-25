package web

import (
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/runs"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Handler holds shared dependencies for all web handlers.
type Handler struct {
	logs           logBudget
	agent          agent.Agent
	store          store.StackStore
	recipes        store.RecipeStore
	git            *git.Runner
	auth           *auth.Authenticator
	schemas        schemaCache
	dev            bool // read templates and static files from the source tree
	devFS          fs.FS
	engine         string
	deployTimeout  time.Duration
	hosts          *hostsAccess
	localConsole   *localConsole
	sourceHistory  *sourceHistoryAccess
	driftCache     driftCache
	metrics        metricsData
	imageUpdates   imageUpdates
	bringStartFile string // settings of stacks brought in; "" when there are none
	gitCredentials *gitcred.Store
	registryLogins *registrylogin.Store
	destinations   *destinations.Store
	// repos is nil where repositories cannot be connected.
	repos             *repos.Service
	repositoryMoved   func(string)
	catalogSources    *catalog.Sources
	agents            *agents.Server
	files             *hostdeploy.FileSettingsStore
	webhooks          *webhooks.Service
	webhookDispatcher webhooks.TriggerDispatcher
	runs              *runs.Service
	groups            *groups.Service
	// groupRules serialises the writing of the rules that stacks have from
	// their groups.
	groupRules sync.Mutex
	// groupRuleProblems says, by stack ID, why a group's rule was not saved.
	groupRuleProblems atomic.Pointer[map[string]string]
	moves             *moves.Service
	// storageWaits names the services of a stack that wait for storage, and
	// since when; nil without webhooks.
	storageWaits   func(*store.Stack) ([]string, time.Time)
	backup         BackupControl
	backupMu       sync.Mutex
	backupOutcomes map[string]stashedOutcome
	secrets        *secretfiles.Manager
	audit          *audit.Store
	hostDeploy     *hostdeploy.Service
	// localDeploys routes local stacks through hostDeploy as hostdeploy.LocalHost.
	// localDeploysOff, when set, says why they cannot deploy.
	localDeploys    bool
	localDeploysOff string
	// metricsHistory, when set, is what the host pages chart over time.
	metricsHistory metricshistory.History
	// localCache reuses a description of Brine's own machine for a moment.
	localCache localHostCache
	// machine is the engine's own name, when Brine's agent does not run.
	machine machineCache
	// lastSamples are each host's newest live metrics, and lastDeploys what
	// the deploy records last said of each stack.
	lastSamples sampleCache
	lastDeploys deployCache
	sources     sourceCache
	// usage shares one read of a stack's CPU and memory between pages.
	usage usageCache
	// localStackData is where Brine's own agent keeps the stacks' bound files.
	localStackData string
	// pairingOff, when set, says why no host can be paired. loopbackOnly says
	// Brine listens on this computer only.
	pairingOff   string
	loopbackOnly bool
	// gitAuto is the last Git auto-deploy pass of each stack, as the poller
	// noted it; gitAutoMu guards it.
	gitAutoMu sync.Mutex
	gitAuto   map[string]GitAutoDeployStatus

	mu sync.RWMutex
	ts *templateSet // cached template set (nil in dev mode)
	// networkRange is the file of Settings → General's range for new networks.
	networkRange string
}

// New creates a Handler.
func New(ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, engine string, dev bool, authn *auth.Authenticator, deployTimeout time.Duration) *Handler {
	h := &Handler{
		agent:         ag,
		store:         st,
		recipes:       rs,
		git:           gr,
		auth:          authn,
		engine:        engine,
		dev:           dev,
		devFS:         os.DirFS("internal/web"),
		deployTimeout: deployTimeout,
	}
	if ag != nil && ag.Dill() != nil && st != nil {
		ag.Dill().Held = func(stack string) error {
			if h.hostDeploy != nil {
				return h.hostDeploy.AgentSourceHeld(stack)
			}
			return hostdeploy.HeldBy(st, stack)
		}
	}
	return h
}

// EnableAudit is startup-only, before requests are served.
func (h *Handler) EnableAudit(store *audit.Store) { h.audit = store }

// PrepareTemplates parses the page templates and caches them, so the first
// request does not spend hundreds of milliseconds parsing them, which it would
// otherwise do inside its own deadline or a shutdown's grace period. Call it at
// startup. In dev mode templates are read again on every request, so it does
// nothing.
func (h *Handler) PrepareTemplates() error {
	if h.dev {
		return nil
	}
	_, err := h.templates()
	return err
}

// TemplatesReady reports whether the page templates are parsed and cached. It
// is for tests of startup order; it is not a health check.
func (h *Handler) TemplatesReady() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.ts != nil
}

// templates returns the parsed template set, using the cache unless in dev mode.
func (h *Handler) templates() (*templateSet, error) {
	if h.dev {
		return parseTemplatesFS(h.devFS)
	}
	h.mu.RLock()
	ts := h.ts
	h.mu.RUnlock()
	if ts != nil {
		return ts, nil
	}
	// Parse once and cache.
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ts != nil {
		return h.ts, nil
	}
	ts, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	h.ts = ts
	return ts, nil
}
