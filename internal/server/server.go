package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/remoteui"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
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
	router       http.Handler
	web          *web.Handler
	mount        *api.Startup
	authn        *auth.Authenticator
	remoteCancel context.CancelFunc
	// drain, when set, runs first when Brine stops: running deploys finish
	// while Brine still answers. See SetShutdownDrain.
	drain func() time.Time
	// stopping are the workers a stopping Brine waits for after the drain, so
	// each records how what it started ended.
	stopping           []stoppingWorker
	remoteDeploy       *remoteui.Deployment
	targetRegistry     *targetregistry.Registry
	remoteReadLeases   remoteui.ReadLeaseProvider
	remoteSampleOffset int
	targetJournalScope string
	webhooks           *webhooks.Service
	webhookDispatcher  webhooks.TriggerDispatcher
	metadata           *metadataWorker
	backup             *backup.Runner
	backupContext      context.Context
	Version            string // recorded in backup manifests
	secrets            *secretfiles.Manager
	localSecrets       secretfiles.Local
}

// New wires up all dependencies and returns a ready-to-run server.
func New(cfg *config.Config, ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, authn *auth.Authenticator) *Server {
	r := chi.NewRouter()
	// Do not trust client-supplied forwarding headers for login rate limiting.
	// Do not log request URLs: query strings may contain sensitive data.
	r.Use(middleware.Recoverer)
	r.Use(middleware.CleanPath)

	// The audit log is always on. It wraps the outermost handler (see
	// installAudit), so it sees remote and webhook requests that never reach this
	// router, and sits before authentication so refusals made there are recorded.
	auditLog := audit.Open(cfg.EffectiveAuditDir(), cfg.AuditMaxBytes)

	// Authentication guards every route except the login page, static assets,
	// and the health endpoint.
	r.Use(authn.Middleware)

	// Login is public; logout requires authentication and CSRF for sessions.
	if authn.RecoveryEnabled() {
		r.Get("/recover-member", authn.HandleRecovery)
		r.Post("/recover-member", authn.HandleRecovery)
	}
	r.Get("/accept-invitation", authn.HandleMemberInvite)
	r.Post("/accept-invitation", authn.HandleMemberInvite)
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)

	timeouts := httpx.Timeouts{
		Default:   cfg.RequestTimeout,
		Lifecycle: cfg.DeployTimeout + time.Minute,
	}

	// Web / HTMX routes and shared source-save policy for the API.
	h := web.New(ag, st, rs, gr, cfg.Engine, cfg.Dev, authn, cfg.DeployTimeout)
	mount := api.MountObservingSourceSaves(r, ag, st, rs, gr, cfg.Engine, timeouts, cfg.DeployTimeout, h.BeginSourceSave)
	if cfg.StagingSocket != "" && cfg.StagingIdentity != "" {
		h.EnableLocalStaging(cfg)
	}
	if cfg.LocalConsoleOrigin != "" {
		h.EnableLocalConsole(cfg.LocalConsoleOrigin)
	}
	h.EnableAudit(auditLog)
	s := &Server{audit: auditLog, mux: r, cfg: cfg, agent: ag, store: st, recipes: rs, git: gr, router: r, web: h, authn: authn, mount: mount}
	// Parse the page templates before any request, so no request pays for it.
	// Run refuses to start if they don't parse.
	s.templatesErr = h.PrepareTemplates()
	s.installSecrets()
	h.EnableSecrets(s.secrets, s.localSecrets)
	web.Mount(r, h, timeouts)

	if cfg.BackupDir != "" {
		r.Get("/api/backup", s.backupRoutes)
		r.Post("/api/backup", s.backupRoutes)
	}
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
	s.router = audit.Middleware(s.audit, s.mux)(s.base)
}

// Run starts HTTP and any configured remote Git worker until ctx is cancelled.
func (s *Server) Run(ctx context.Context) (runErr error) {
	defer s.web.CloseStaging()
	defer s.web.CloseLocalConsole()
	defer func() {
		if s.remoteDeploy != nil {
			s.remoteDeploy.Close()
		}
	}()
	if err := s.cfg.Validate(); err != nil {
		return err
	}
	if s.templatesErr != nil {
		return fmt.Errorf("parse page templates: %w", s.templatesErr)
	}
	if s.cfg.LocalAttemptHistoryDir != "" {
		if s.authn == nil || !s.authn.Enabled() {
			return localattempts.ErrUnavailable
		}
		attempts, err := localattempts.Open(s.cfg.LocalAttemptHistoryDir)
		if err != nil {
			return err
		}
		defer func() { runErr = errors.Join(runErr, attempts.Close()) }()
		s.mount.SetLocalAttempts(attempts)
		s.web.EnableLocalAttemptHistory(attempts)
	}
	broker, records, err := s.openSecretSources()
	if err != nil {
		return err
	}
	if broker != nil {
		defer broker.Close()
		s.web.EnableLegacyBroker(broker, records)
		if local, ok := s.agent.(*agent.LocalAgent); ok {
			local.AddSecretRecordLookup(broker.Protected)
		}
		installBrokerLegacyGates(s.agent.Dill(), broker)
	}
	if s.cfg.SourceHistoryDir != "" {
		archive, err := snapshothistory.OpenSourceArchive(s.cfg.SourceHistoryDir, s.cfg.SourceHistoryKey, s.cfg.DataDir, s.cfg.SourceHistoryLimits)
		if err != nil {
			return fmt.Errorf("open source history: %w", err)
		}
		defer archive.Close()
		if err = s.web.EnableSourceHistory(archive); err != nil {
			return err
		}
		s.mount.SetSourceRevision(s.web.RetainedRevisionOf)
	}
	if s.cfg.RemoteEnabled {
		if err := s.prepareRemote(nil); err != nil {
			return err
		}
	}
	if s.remoteDeploy != nil && broker != nil {
		s.remoteDeploy.SetLegacyGuard(broker.WithUnprotected)
	}
	if s.remoteCancel != nil {
		defer s.remoteCancel()
	}
	s.metadata = s.beginRestartMetadata(ctx)
	defer func() {
		if err := s.metadata.stop(5 * time.Second); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	history := beginOptionalMetricsHistory(ctx, s.cfg)
	defer func() {
		if err := history.stop(5 * time.Second); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	// Do not start background mutations until the configuration is validated.
	workerCtx, stopWorkers := context.WithCancel(ctx)
	defer stopWorkers()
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
	// Stops before the webhook and broker stores it reads are closed.
	defer s.startBackups(workerCtx, broker)()
	if s.agent != nil && s.agent.Dill() != nil {
		rewritten := make(chan struct{})
		go func() { defer close(rewritten); s.rewriteSecrets(workerCtx) }()
		// Runs before the stores the rewrite reads are closed.
		defer func() { stopWorkers(); <-rewritten }()
	}
	// Git auto-deploy for stacks that deploy through an agent. Runs before the
	// stores its passes read are closed.
	if s.web != nil && s.git != nil {
		deployer := newGitAutoDeployer(s.web, s.store)
		deployer.localReview = s.cfg.StagingSocket != ""
		autoDeployed := make(chan struct{})
		s.stopping = append(s.stopping, stoppingWorker{"Git auto-deploy", autoDeployed})
		go func() { defer close(autoDeployed); deployer.run(workerCtx) }()
		defer func() { stopWorkers(); <-autoDeployed }()
	}
	if s.remoteDeploy != nil {
		go s.remoteDeploy.RunGit(workerCtx)
	}
	addr := net.JoinHostPort(s.cfg.Bind, s.cfg.Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      s.router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 0, // disabled for SSE streams
		IdleTimeout:  60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("brine listening on http://%s\n", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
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
		history.cutoff()
		s.metadata.cutoff()
		// Cancel snapshot transfers and hijacked sockets before HTTP shutdown.
		s.web.CloseStaging()
		s.web.CloseLocalConsole()
		if s.remoteCancel != nil {
			s.remoteCancel()
		}
		return shutdownHTTP(srv, 10*time.Second)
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

func shutdownHTTP(srv *http.Server, grace time.Duration) error {
	shutCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		// Report the failed drain and force-close lingering connections.
		return errors.Join(err, srv.Close())
	}
	return nil
}
