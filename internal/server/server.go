package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/engine"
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
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// Deps is what a Brine is made of. Whoever opened a part closes it, after Run.
type Deps struct {
	Config  *config.Config
	Agent   agent.Agent
	Stacks  *store.FSStore
	Recipes store.RecipeStore
	Git     *git.Runner
	Auth    *auth.Authenticator
	// Hosts are Brine's own agent and the paired hosts, each where there is one.
	Hosts *deploys.Hosts
	// Settings is what the settings file names; nil is none.
	Settings *settingsfile.File

	// Pairing adds and removes paired hosts, and Links takes their agents'
	// connections. PairingOff says why no host can be paired, one sentence that the
	// Hosts page shows.
	Pairing    hosts.Pairing
	Links      http.Handler
	PairingOff string
	// Drain runs first when Brine stops. It returns once the deploys that Brine's own
	// agent is running have finished or its wait ran out, with the time by which the
	// stop must be over.
	Drain func() time.Time
}

// Server is the brine HTTP server.
type Server struct {
	Deps
	mux     chi.Router   // the routes, which the audit log names requests by
	router  http.Handler // the routes and all that wraps them
	web     *web.Handler
	workers workers

	audit          *audit.Store
	secrets        *secretfiles.Manager
	registryLogins *registrylogin.Store
	catalogs       *catalog.Sources
	versions       *history.History
	repos          *repos.Service
	deploys        *deploys.Service
	gitDeployer    *deploys.AutoDeployer
	groups         *groups.Service
	routines       *routines.Service
	moves          *moves.Service
	destinations   *destinations.Store
	agents         *agents.Server // what agents may do; see propose.go
	limits         *hostdeploy.LimitStore
	switches       *switches.Switches

	// Each of these is nil where Brine was started without it. Whether it is on
	// is for switches to say. webhooks also holds the alerts and the schedules,
	// which no switch turns off.
	webhooks          *webhooks.Service
	webhookDispatcher webhooks.TriggerDispatcher
	keeper            *keeper // starts and restarts apps by itself; with sign-in
	health            healthMemory
	backup            *backup.Runner
	history           metricshistory.History
}

// New opens what Brine keeps in its data folder and returns a server that Run
// starts. Nothing works in the background before that.
func New(d Deps) (_ *Server, err error) {
	for _, need := range []struct {
		what    string
		missing bool
	}{
		{"Config", d.Config == nil}, {"Agent", d.Agent == nil}, {"Stacks", d.Stacks == nil}, {"Recipes", d.Recipes == nil},
		{"Git", d.Git == nil}, {"Auth", d.Auth == nil}, {"Hosts", d.Hosts == nil},
	} {
		if need.missing {
			return nil, errors.New("the server needs " + need.what)
		}
	}
	cfg := d.Config
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if d.Settings == nil {
		d.Settings = &settingsfile.File{}
	}
	s := &Server{
		Deps: d, workers: newWorkers(),
		audit:          audit.Open(cfg.EffectiveAuditDir(), cfg.AuditMaxBytes),
		secrets:        secretfiles.NewManager(secretfiles.NewStore(cfg.DataDir, d.Stacks)),
		registryLogins: registrylogin.Open(cfg.DataDir),
		catalogs:       catalog.NewSources(cfg.DataDir, d.Git),
	}
	defer func() {
		if err != nil {
			_ = s.close()
		}
	}()
	s.openSwitches()
	s.versions = history.Open(context.Background(), cfg.DataDir, d.Stacks, d.Git)
	s.versions.Name = s.versionName
	if err := s.openSecretSources(); err != nil {
		return nil, err
	}
	if err := s.openDeploys(); err != nil {
		return nil, err
	}
	s.groups = groups.Open(filepath.Join(cfg.DataDir, "groups.json"), groups.Stacks(d.Stacks, hostNames{s}))
	s.routines = routines.Open(filepath.Join(cfg.DataDir, "routines.json"), routineDoes{s})
	s.deploys.Maintained = s.maintained
	s.moves = moves.Open(filepath.Join(cfg.DataDir, "moves"), moveWork{deploys.MoveWork{Deploys: s.deploys}, s})
	// A name stays with a stack on both hosts of its move while it runs.
	s.Stacks.SetHeld(func(host, name string, except store.StackID) bool {
		return s.moves.Holds(cmp.Or(host, hostdeploy.LocalHost), name, except)
	})
	s.agents = s.openAgents()
	s.destinations = destinations.Open(cfg.DataDir)
	if err := s.openWebhooks(); err != nil {
		if s.on(switches.Webhooks) {
			return nil, err
		}
		log.Printf("alerts, schedules and starting apps again do not work: %v", err)
		s.closeWebhooks()
	}
	s.openMetricsHistory()
	s.openBackups()
	if err := s.route(); err != nil {
		return nil, err
	}
	s.switches.OnChange(s.switched)
	return s, nil
}

// versionName is what a version's commit calls who made it.
func (s *Server) versionName(by string) string {
	if by == auth.LocalOwner {
		return s.Auth.OwnerName()
	}
	return strings.TrimPrefix(by, "sso:")
}

// close closes what New opened, once nothing works with it any more.
func (s *Server) close() error {
	s.workers.stop()
	if store, ok := s.history.(*metricshistory.Store); ok {
		store.Close()
	}
	if s.webhooks != nil {
		return s.webhooks.Close()
	}
	return nil
}

// route makes the pages, the API and the handler that answers for all of it.
func (s *Server) route() error {
	cfg, authn := s.Config, s.Auth
	timeouts := httpx.Timeouts{Default: cfg.RequestTimeout, Lifecycle: cfg.DeployTimeout + time.Minute}
	// The pages and the API read hosts through one fleet, which keeps what it read.
	reads := fleet.New(s.Hosts.Paired)
	pages := web.Deps{
		Fleet: reads,
		Agent: s.Agent, Stacks: s.Stacks, Recipes: s.Recipes, Git: s.Git, Auth: authn, Audit: s.audit, Deploys: s.deploys, Secrets: s.secrets,
		RegistryLogins: s.registryLogins, Destinations: s.destinations, Repos: s.repos, Catalogs: s.catalogs, Agents: s.agents,
		Groups: s.groups, Routines: s.routines, Moves: s.moves, RepositoryMoved: s.gitDeployer.Owe, DataDir: cfg.DataDir,
		Engine: cfg.Engine, EngineAddress: cmp.Or(cfg.EngineSocket, engine.DefaultHost(cfg.Engine)), Timeouts: timeouts, DeployTimeout: cfg.DeployTimeout, Dev: cfg.Dev,
		Paired: s.Hosts.Paired, Pairing: s.Pairing, PairingOff: s.PairingOff, LoopbackOnly: s.Hosts.Paired != nil && net.ParseIP(cfg.Bind).IsLoopback(),
		Webhooks: s.webhooks, WebhooksFailed: s.webhooks == nil && authn.Enabled(), Triggers: s.webhookDispatcher, History: s.history, Versions: s.versions, Metrics: true,
		Switches: s.switches,
		Hidden:   hidden.Open(filepath.Join(cfg.DataDir, hidden.File)),
		File:     s.Settings, Started: startedSettings(cfg),
	}
	if s.Hosts.Local != nil {
		if abs, err := filepath.Abs(cfg.DataDir); err == nil {
			pages.LocalData = filepath.Join(abs, "local-agent", "stacks")
		}
	}
	// Paired hosts give their own permission, so this is set up whether or not
	// the console on this host is on.
	if !cfg.Dev {
		pages.Console = &web.Console{Local: true, Secure: cfg.SecureCookies}
	}
	if s.backup != nil {
		pages.Backup = webBackup{s}
	}
	var err error
	if s.web, err = web.New(pages); err != nil {
		return err
	}
	// Not before web: the file names stacks by their hosts' names, which it says.
	if err := s.applySettingsFile(); err != nil {
		return err
	}
	if !cfg.Dev {
		// Now, so that no request waits for it.
		if err := web.ParseTemplates(); err != nil {
			return err
		}
	}
	answers, err := api.New(api.Deps{
		Agent: s.Agent, Stacks: s.Stacks, Recipes: s.Recipes, Git: s.Git, Versions: s.versions, Timeouts: timeouts, DeployTimeout: cfg.DeployTimeout, Engine: cfg.Engine,
		Deploys: s.deploys, Words: s.refusalWords, DataUnknownNote: s.web.DataUnknownNote, Attention: s.web.Attention, Disk: s.deploys.Requests, LocalOff: s.deploys.LocalOff(), Paired: s.Hosts.Paired, Names: s.web, Agents: s.Hosts,
		Fleet:             reads,
		Fetch:             func(ctx context.Context, id string) error { _, err := s.repos.Fetch(ctx, id); return err },
		RemoveSecretFiles: s.deploys.RemoveSecretFiles, OnDeleted: s.forgetStack, Marked: s.deploys.MarkedOn,
	})
	if err != nil {
		return err
	}

	r := chi.NewRouter()
	s.mux = r
	// Forwarding headers are read only from --trusted-proxy, below.
	// Do not log request URLs: query strings may contain sensitive data.
	r.Use(middleware.Recoverer)
	r.Use(middleware.CleanPath)
	// Before authentication, which reads the form for its CSRF token.
	r.Use(boundBodies)
	// Authentication guards every route except the login page, static assets,
	// and the health endpoint.
	r.Use(authn.Middleware)
	r.Use(tellToken(cfg.Version))
	r.Use(audit.Throttle)
	r.Use(s.shownStack)
	r.Use(web.SharedReads)
	authn.SetPages(s.web.Pages)
	// The role table is read against the router's own patterns.
	authn.SetRoutes(r)
	authn.SetGit(func() bool { return s.on(switches.GitAccess) })
	// An address says a stack's host and name; audit and sign-in go by the ID.
	hostOf := func(hostName string) string {
		if host, ok := hosts.ByAddressName(hostNames{s}, hostName); ok {
			return cmp.Or(host, audit.LocalHost)
		}
		return hostName
	}
	folderOf := func(host, name string) store.StackID {
		if host == audit.LocalHost {
			host = ""
		}
		return s.Stacks.FolderOf(host, name)
	}
	s.audit.SetStacks(hostOf, folderOf)
	authn.SetStacks(func(hostName, name string) (store.StackID, time.Time, error) {
		stack, err := hosts.FindStack(s.Stacks, hostNames{s}, hostName, name)
		if err != nil {
			return folderOf(hostOf(hostName), name), time.Time{}, err
		}
		return stack.ID, stack.CreatedAt, nil
	})

	authn.SetStackFiles(func(id store.StackID) (time.Time, bool, error) {
		stack, err := s.Stacks.Get(id)
		if err != nil {
			return time.Time{}, false, err
		}
		return stack.CreatedAt, stack.Git != nil, nil
	})
	authn.SetGroups(s.accessGroups)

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
	answers.Mount(r)
	s.web.Mount(r)
	s.agents.Mount(r)
	// Always registered, and 404 while off, as other optional routes are.
	r.Get("/metrics", func(w http.ResponseWriter, r *http.Request) { s.web.ServeMetrics(w, r, cfg.Version) })
	if s.backup != nil {
		r.Get("/api/backup", s.backupRoutes)
		r.Post("/api/backup", s.backupRoutes)
	}
	r.Get("/api/metrics-history/clear", s.metricsHistoryClear)
	r.Post("/api/metrics-history/clear", s.metricsHistoryClear)

	// The audit log is always on. It is outside of everything else, so it sees
	// webhook requests that never reach the router, and refused sign-ins.
	s.router = httpx.PageHeaders(auth.TrustProxies(cfg.TrustedProxies, audit.Middleware(s.audit, r)(s.withLinks(s.withWebhookIngress(r)))))
	return nil
}

// withLinks sends agents' connections to Links. They do not pass through Brine's
// sign-in: an agent has no account, and proves its key inside the connection
// instead.
func (s *Server) withLinks(next http.Handler) http.Handler {
	if s.Links == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == agentlink.Path {
			s.Links.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostWatchInterval is how often each host's containers are read in the
// background.
const hostWatchInterval = time.Minute

// checkSavedInterval is how soon after a save its source is planned.
const checkSavedInterval = 15 * time.Second

// work starts everything that Brine does by itself.
func (s *Server) work() {
	// Before the queue starts, so that what a routine is no longer to send leaves
	// it first.
	s.routines.Resume(s.workers.ctx)
	if s.webhooks != nil {
		s.dropRoutineHooks(s.workers.ctx)
		s.workWebhooks()
	}
	s.workers.start("the alerts of what needs attention", func(ctx context.Context) { s.alertFindings(ctx, findingAlertsInterval) })
	s.workers.start("a routine", func(ctx context.Context) { s.routines.Schedule(ctx); s.routines.Wait() })
	s.workers.start("a move", s.moves.Run)
	s.workers.start("the waiting for jobs", s.deploys.RunWaits)
	s.workers.start("the scheduled jobs", s.deploys.RunSchedules)
	s.workers.start("the groups of lines", s.watchGroups)
	if s.backup != nil {
		s.workers.start("a backup", func(ctx context.Context) { s.backup.Schedule(ctx, s.nextBackup) })
	}
	// Paired hosts are read for Attention and webhooks.
	if watcher := s.web.HostWatcher(s.observeHost); watcher != nil {
		s.workers.start("the reading of paired hosts", func(ctx context.Context) { watcher.Run(ctx, hostWatchInterval) })
	}
	s.workUpgrades()
	// Newer images are looked for through each stack's host.
	s.workers.start("the search for newer images", s.deploys.Updates().Run)
	// Scrapes never ask this machine's engine; this does, for them, as the
	// watcher of paired hosts never reads it.
	s.workers.start("the reading of containers for metrics", func(ctx context.Context) {
		s.follow(ctx, switches.Metrics, func(ctx context.Context) { s.web.WatchLocalContainers(ctx, hostWatchInterval) })
	})
	s.workers.start("the writing of secret files", s.rewriteSecrets)
	s.workers.start("Git auto-deploy", s.gitDeployer.Run)
	s.workers.start("the fetching of repositories", func(ctx context.Context) { s.repos.Run(ctx, s.gitDeployer.Owe) })
	s.workers.start("the settling of open requests", func(ctx context.Context) { s.settleRequests(ctx, settleRequestsInterval) })
	s.workers.start("the check of saved changes", func(ctx context.Context) { s.deploys.CheckSaved(ctx, checkSavedInterval) })
}

// Listen takes the port Brine answers on. Connections wait until Run serves them.
func Listen(cfg *config.Config) (net.Listener, error) {
	return listen(net.JoinHostPort(cfg.Bind, cfg.Port), cfg.TrustedProxies)
}

// Run answers on listener until ctx is cancelled, and closes what New opened.
func (s *Server) Run(ctx context.Context, listener net.Listener) (runErr error) {
	defer listener.Close()
	defer func() { runErr = errors.Join(runErr, s.close()) }()
	defer s.web.CloseLocalConsole()
	defer context.AfterFunc(ctx, s.workers.end)()
	s.logUnreadableState()
	stopHistory := s.recordMetricsHistory()
	defer stopHistory()
	s.work()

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
		if s.Drain != nil {
			// The workers stopped with ctx, but one may still be waiting for
			// a deploy the drain cancelled, to record how it ended. Only a
			// Brine with its own agent has such deploys.
			s.workers.await(time.Until(s.Drain()))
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

// accessGroups are the groups as a person's lines read them. A stack that cannot
// be read, or was made again under the ID, is in none.
func (s *Server) accessGroups() (map[string]auth.Group, error) {
	all, err := s.groups.List()
	if err != nil {
		return nil, err
	}
	out := map[string]auth.Group{}
	for _, g := range all {
		group := auth.Group{Name: g.Name}
		for _, m := range g.Stacks {
			if m.Unreadable {
				continue
			}
			stack, err := s.Stacks.Get(m.Stack)
			if err != nil || webhooks.StackID(stack.ID, stack.CreatedAt) != m.Identity {
				continue
			}
			group.Stacks = append(group.Stacks, auth.BoundStack{ID: stack.ID, Name: stack.Name, Made: stack.CreatedAt})
		}
		out[g.ID] = group
	}
	return out, nil
}

// hostNames is what web calls each host, for what is opened before web is.
type hostNames struct{ s *Server }

func (n hostNames) HostName(id string) string { return n.s.web.HostName(id) }

func (n hostNames) HostNamed(ctx context.Context, name string) (string, bool) {
	return n.s.web.HostNamed(ctx, name)
}
