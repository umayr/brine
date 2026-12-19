package web

import (
	"github.com/umayr/brine/internal/hostdeploy"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brokerapp"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/projectreview"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Handler holds shared dependencies for all web handlers.
type Handler struct {
	agent             agent.Agent
	store             store.StackStore
	recipes           store.RecipeStore
	git               *git.Runner
	auth              *auth.Authenticator
	dev               bool // read templates and static files from the source tree
	devFS             fs.FS
	engine            string
	deployTimeout     time.Duration
	stagingConfig     *config.Config
	stagingStore      *projectreview.Store
	stagingAdmission  chan struct{}
	stagingLifecycle  *stagingLifecycle
	remoteEnabled     bool
	remoteTargets     RemoteTargetLister
	hosts             *hostsAccess
	localConsole      *localConsole
	sourceHistory     *sourceHistoryAccess
	localAttempts     localattempts.Reader
	webhooks          *webhooks.Service
	webhookDispatcher webhooks.TriggerDispatcher
	backup            BackupControl
	backupMu          sync.Mutex
	backupOutcomes    map[string]stashedOutcome
	broker            *brokerapp.Service
	brokerMigrations  *legacybroker.Records
	secrets           *secretfiles.Manager
	localSecrets      secretfiles.Local
	brokerController  *brokerapp.Controller
	brokerTargets     brokerTargetOpener
	brokerObserver    brokerapp.ExecutionObserver
	audit             *audit.Store
	hostDeploy        *hostdeploy.Service
	// localDeploys routes local stacks through hostDeploy as hostdeploy.LocalHost.
	localDeploys bool

	mu sync.RWMutex
	ts *templateSet // cached template set (nil in dev mode)
}

// New creates a Handler.
func New(ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, engine string, dev bool, authn *auth.Authenticator, deployTimeout time.Duration) *Handler {
	return &Handler{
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
}

// EnableAudit is startup-only, before requests are served.
func (h *Handler) EnableAudit(store *audit.Store) { h.audit = store }

// EnableBroker is startup-only, before requests are served.
func (h *Handler) EnableBroker(service *brokerapp.Service) {
	h.broker = service
	if service.Enabled() {
		h.brokerController, _ = brokerapp.NewController(service, h.brokerGuard)
		if h.brokerController != nil {
			h.brokerController.SetExecutionObserver(h.brokerObserver)
		}
	}
}

// SetBrokerExecutionObserver is startup-only and preserves initialization order.
func (h *Handler) SetBrokerExecutionObserver(observer brokerapp.ExecutionObserver) {
	h.brokerObserver = observer
	if h.brokerController != nil {
		h.brokerController.SetExecutionObserver(observer)
	}
}

// EnableRemoteNavigation is called before serving after successful remote initialization.
func (h *Handler) EnableRemoteNavigation() { h.remoteEnabled = true }

// EnableLocalAttemptHistory is startup-only; the caller owns the open store.
func (h *Handler) EnableLocalAttemptHistory(s localattempts.Reader) { h.localAttempts = s }

// LocalAttempts returns the local attempt history, or nil when it is off.
func (h *Handler) LocalAttempts() localattempts.Reader { return h.localAttempts }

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
