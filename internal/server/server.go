package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Server is the brine HTTP server.
type Server struct {
	cfg          *config.Config
	templatesErr error // from parsing the page templates in New; Run refuses to start with it
	audit        *audit.Store
	mux          chi.Router   // the chi router, used to resolve route patterns for audit entries
	base         http.Handler // everything that serves requests, before the audit wrapper
	agent        agent.Agent
	deploys      *hostdeploy.Service // shared by paired hosts and Brine's own agent; see hosts.go
	deployDir    *deployDirectory
	store        store.StackStore
	recipes      store.RecipeStore
	git          *git.Runner
	repos        *repos.Service
	router       http.Handler
	web          *web.Handler
	mount        *api.Startup
	authn        *auth.Authenticator
	catalogs     *catalog.Sources
	// drain, when set, runs first when Brine stops: running deploys finish
	// while Brine still answers. See SetShutdownDrain.
	drain func() time.Time
	// stopping are the workers a stopping Brine waits for after the drain, so
	// each records how what it started ended.
	stopping          []stoppingWorker
	gitDeployer       *gitAutoDeployer
	webhooks          *webhooks.Service
	webhookDispatcher webhooks.TriggerDispatcher
	agents            *agents.Server // what agents may do; see propose.go
	backup            *backup.Runner
	backupContext     context.Context
	history           metricshistory.History // nil when metrics history is off or was not opened
	Version           string                 // recorded in backup manifests
	secrets           *secretfiles.Manager
	registryLogins    *registrylogin.Store
	// runs are the saved runs; runLife ends when Brine stops starting steps.
	runs       *runs.Service
	runLife    context.Context
	endRunLife context.CancelFunc
	// moves are the stacks being moved to another host with their data.
	moves *moves.Service
	// keeper starts and restarts apps by itself; nil without webhooks.
	keeper *keeper
}

// New wires up all dependencies and returns a ready-to-run server.
func New(cfg *config.Config, ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, authn *auth.Authenticator) *Server {
	r := chi.NewRouter()
	// Forwarding headers are read only from --trusted-proxy; see installAudit.
	// Do not log request URLs: query strings may contain sensitive data.
	r.Use(middleware.Recoverer)
	r.Use(middleware.CleanPath)
	// Before authentication, which reads the form for its CSRF token.
	r.Use(middleware.RequestSize(maxRequestBody))

	// The audit log is always on. It wraps the outermost handler (see
	// installAudit), so it sees remote and webhook requests that never reach this
	// router, and sits before authentication so refusals made there are recorded.
	auditLog := audit.Open(cfg.EffectiveAuditDir(), cfg.AuditMaxBytes)

	// Authentication guards every route except the login page, static assets,
	// and the health endpoint.
	r.Use(authn.Middleware)
	r.Use(audit.Throttle)
	r.Use(web.SharedReads)
	// The role table is read against the router's own patterns.
	authn.SetRoutes(r)
	if st != nil {
		authn.SetStacks(func(name string) (time.Time, error) {
			stack, err := st.Get(name)
			if err != nil {
				return time.Time{}, err
			}
			return stack.CreatedAt, nil
		})
	}

	// Login is public; logout requires authentication and CSRF for sessions.
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)
	r.Get("/login/factor", authn.HandleSignInFactor)
	r.Post("/login/factor", authn.HandleSignInFactor)
	r.Get("/settings/second-factor", authn.HandleFactors)
	r.Post("/settings/second-factor", authn.HandleFactors)
	if authn.OIDCEnabled() {
		r.Get("/login/oidc", authn.HandleSSOStart)
		r.Get(audit.SignInPath, authn.HandleSSOCallback)
	}

	timeouts := httpx.Timeouts{
		Default:   cfg.RequestTimeout,
		Lifecycle: cfg.DeployTimeout + time.Minute,
	}

	// Web / HTMX routes and shared source-save policy for the API.
	h := web.New(ag, st, rs, gr, cfg.Engine, cfg.Dev, authn, cfg.DeployTimeout)
	mount := api.MountObservingSourceSaves(r, ag, st, rs, gr, timeouts, cfg.DeployTimeout, h.BeginSourceSave)
	mount.UseEngine(cfg.Engine)
	// Paired hosts give their own permission, so this is set up without --console.
	if !cfg.Dev {
		h.EnableConsole(cfg.Console, cfg.SecureCookies)
	}
	h.EnableAudit(auditLog)
	logins := registrylogin.Open(cfg.DataDir)
	h.EnableRegistryLogins(logins)
	h.EnableDestinations(destinations.Open(cfg.DataDir))
	var catalogs *catalog.Sources
	if gr != nil {
		gr.Credentials = gitcred.Open(cfg.DataDir)
		gr.Settings = git.OpenSettings(cfg.DataDir)
		h.EnableGitCredentials(gr.Credentials)
		catalogs = catalog.NewSources(cfg.DataDir, gr)
		h.EnableCatalog(catalogs)
	}
	s := &Server{catalogs: catalogs, registryLogins: logins, audit: auditLog, mux: r, cfg: cfg, agent: ag, store: st, recipes: rs, git: gr, router: r, web: h, authn: authn, mount: mount}
	if stacks, ok := st.(repos.Stacks); ok && gr != nil {
		s.repos = repos.New(cfg.DataDir, stacks, gr, h.LockStack)
		s.repos.SetRequests(h)
		h.EnableRepositories(s.repos)
		mount.UseRepositoryFetch(func(ctx context.Context, id string) error {
			_, err := s.repos.Fetch(ctx, id)
			return err
		})
	}
	// Parse the page templates before any request, so no request pays for it.
	// Run refuses to start if they don't parse.
	s.templatesErr = h.PrepareTemplates()
	mount.SetAgents(s.deployDirectory())
	s.installSecrets()
	s.enableRuns()
	s.enableGroups()
	s.enableMoves()
	h.EnableSecrets(s.secrets)
	web.Mount(r, h, timeouts)
	// Always registered, and 404 while off, as other optional routes are.
	if cfg.Metrics {
		h.EnableMetrics(s.hostDeploys().Store)
	}
	r.Get("/metrics", func(w http.ResponseWriter, r *http.Request) { h.ServeMetrics(w, r, s.Version) })

	s.mountAgents(r)

	if cfg.BackupDir != "" {
		r.Get("/api/backup", s.backupRoutes)
		r.Post("/api/backup", s.backupRoutes)
	}
	r.Get("/api/metrics-history/clear", s.metricsHistoryClear)
	r.Post("/api/metrics-history/clear", s.metricsHistoryClear)
	s.base = r
	if cfg.WebhooksEnabled {
		s.base = s.withWebhookIngress(r)
	}
	s.installAudit()
	return s
}

// installAudit wraps base, the outermost handler, so every state-changing
// request is recorded whichever branch serves it. Call it again whenever base
// is replaced.
func (s *Server) installAudit() {
	s.router = httpx.PageHeaders(auth.TrustProxies(s.cfg.TrustedProxies, audit.Middleware(s.audit, s.mux)(s.base)))
}

// hostWatchInterval is how often each paired host's containers are read in the
// background.
const hostWatchInterval = time.Minute

// Run starts HTTP until ctx is cancelled.
func (s *Server) Run(ctx context.Context) (runErr error) {
	defer s.web.CloseLocalConsole()
	if err := s.cfg.Validate(); err != nil {
		return err
	}
	if s.templatesErr != nil {
		return fmt.Errorf("parse page templates: %w", s.templatesErr)
	}
	// Before anything works in the background: with the port taken, Brine ends
	// here and cuts nothing off. Connections wait until it serves.
	listener, err := listen(net.JoinHostPort(s.cfg.Bind, s.cfg.Port))
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := s.openSecretSources(); err != nil {
		return err
	}
	s.logUnreadableState()
	if s.cfg.SourceHistoryDir != "" {
		archive, err := snapshothistory.OpenSourceArchive(s.cfg.SourceHistoryDir, s.cfg.SourceHistoryKey, s.cfg.DataDir, s.cfg.SourceHistoryLimits)
		if err != nil {
			return fmt.Errorf("open source history: %w", err)
		}
		defer archive.Close()
		if err = s.web.EnableSourceHistory(archive); err != nil {
			return err
		}
	}
	// Recording stops with the server: every stream ends before the file closes.
	stopHistory := s.startMetricsHistory()
	defer stopHistory()
	// Do not start background mutations until the configuration is validated.
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
	// Made before the webhook worker, which runs passes for push triggers.
	if s.web != nil && s.git != nil {
		s.gitDeployer = newGitAutoDeployer(s.web, s.store)
		s.gitDeployer.tell = s.alertAutoDeploy
	}
	// Also before it, as an update rule acts on what the checks found.
	var checker *updates.Checker
	if s.store != nil && s.cfg.DataDir != "" {
		checker = s.web.EnableImageUpdates(filepath.Join(s.cfg.DataDir, "update-checks.json"))
		s.web.SetBringStart(filepath.Join(s.cfg.DataDir, "brought-in.json"))
		s.web.EnableNetworkRange(filepath.Join(s.cfg.DataDir, "network-range.json"))
	}
	if err := s.prepareWebhooks(workerCtx); err != nil {
		return err
	}
	defer func() {
		if s.webhooks != nil {
			if err := s.webhooks.Close(); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}
	}()
	// What it starts is noted in the webhook store too.
	if s.keeper != nil {
		defer func() { stopWorkers(); s.keeper.wait() }()
	}
	if s.webhooks != nil && s.web.Groups() != nil {
		s.webhooks.SetGroups(s.web.Groups().Identities)
		wait := s.startGroupRules(workerCtx)
		defer func() { stopWorkers(); wait() }()
	}
	// Scheduled runs queue through the webhook store, so stop before it closes.
	if s.runs != nil {
		s.startRuns(workerCtx)
		defer func() { stopWorkers(); s.runs.Wait() }()
	}
	// A move tells the webhook store of its steps.
	if s.moves != nil {
		wait := s.startMoves(workerCtx)
		defer func() { stopWorkers(); wait() }()
	}
	// Stops before the webhook store it reads is closed.
	defer s.startBackups(workerCtx)()
	// Paired hosts are read in the background, for Attention and webhooks.
	// Stops before the webhook store it writes to is closed.
	if watcher := s.web.HostWatcher(s.observeHost); watcher != nil {
		watched := make(chan struct{})
		go func() { defer close(watched); watcher.Run(workerCtx, hostWatchInterval) }()
		defer func() { stopWorkers(); <-watched }()
	}
	// Newer images are looked for in the background, through each stack's host.
	if checker != nil {
		s.web.PublishUpdates()
		checkedUpdates := make(chan struct{})
		go func() { defer close(checkedUpdates); checker.Run(workerCtx) }()
		defer func() { stopWorkers(); <-checkedUpdates }()
	}
	// Scrapes never ask this machine's engine; this does, for them.
	if s.cfg.Metrics {
		looked := make(chan struct{})
		go func() { defer close(looked); s.web.WatchLocalContainers(workerCtx, hostWatchInterval) }()
		defer func() { stopWorkers(); <-looked }()
	}
	if s.agent != nil && s.agent.Dill() != nil {
		rewritten := make(chan struct{})
		go func() { defer close(rewritten); s.rewriteSecrets(workerCtx) }()
		// Runs before the stores the rewrite reads are closed.
		defer func() { stopWorkers(); <-rewritten }()
	}
	// Git auto-deploy for stacks that deploy through an agent. Runs before the
	// stores its passes read are closed.
	if deployer := s.gitDeployer; deployer != nil {
		autoDeployed := make(chan struct{})
		s.stopping = append(s.stopping, stoppingWorker{"Git auto-deploy", autoDeployed})
		go func() { defer close(autoDeployed); deployer.run(workerCtx) }()
		defer func() { stopWorkers(); <-autoDeployed }()
	}
	// Connected repositories are fetched on their intervals.
	if s.repos != nil {
		moved := func(string) {}
		if s.gitDeployer != nil {
			moved = s.gitDeployer.owe
		}
		s.web.SetRepositoryMoved(moved)
		synced := make(chan struct{})
		go func() { defer close(synced); s.repos.Run(workerCtx, moved) }()
		defer func() { stopWorkers(); <-synced }()
	}
	// Open requests are settled by asking their hosts. Runs before the stores
	// it writes to are closed.
	if s.deploys != nil && s.store != nil {
		settled := make(chan struct{})
		go func() { defer close(settled); s.settleRequests(workerCtx, settleRequestsInterval) }()
		defer func() { stopWorkers(); <-settled }()
	}
	reads, endReads := context.WithCancel(context.Background())
	defer endReads()
	srv := &http.Server{
		Handler:      endingReads(reads, s.router),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 0, // disabled for SSE streams
		IdleTimeout:  60 * time.Second,
	}

	// The image's health check reads where Brine listens from here, since the
	// port and address are flags it cannot see.
	if err := writeHealthAddress(listener.Addr().String()); err != nil {
		log.Printf("health check address not written: %v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("brine listening on http://%s\n", listener.Addr())
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		// Deploys still running finish first, while pages, the API and webhooks
		// still answer; no new one starts.
		if s.drain != nil {
			// The workers stopped with ctx, but one may still be waiting for
			// a deploy the drain cancelled, to record how it ended. Only a
			// Brine with its own agent has such deploys.
			deadline := s.drain()
			awaitStopping(s.stopping, time.Until(deadline))
		}
		stopHistory()
		// Close hijacked sockets before HTTP shutdown.
		s.web.CloseLocalConsole()
		// A live page never ends by itself. A page being read gets a second.
		time.AfterFunc(time.Second, endReads)
		err := shutdownHTTP(srv, 10*time.Second)
		s.audit.Flush()
		return err
	}
}

// stoppingWorker is a background worker a stopping Brine waits for: done is
// closed when it has returned.
type stoppingWorker struct {
	name string
	done <-chan struct{}
}

// awaitStopping waits for the workers, for up to grace in all, and logs each
// one still running then.
func awaitStopping(workers []stoppingWorker, grace time.Duration) {
	limit := time.NewTimer(max(grace, 0))
	defer limit.Stop()
	for i, w := range workers {
		select {
		case <-w.done:
		case <-limit.C:
			for _, late := range workers[i:] {
				select {
				case <-late.done:
				default:
					log.Printf("Brine is stopping: %s was still running after %s; what it was waiting for may be recorded as unknown", late.name, grace)
				}
			}
			return
		}
	}
}

// endingReads ends the requests that only read when done ends. The others change
// something, so they go on until they have answered.
func endingReads(done context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(done, cancel)()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

func shutdownHTTP(srv *http.Server, grace time.Duration) error {
	shutCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		// Report the failed drain and force-close lingering connections.
		return errors.Join(err, srv.Close())
	}
	return nil
}
