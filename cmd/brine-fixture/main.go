// Command brine-fixture serves disposable, read-only UI fixtures on localhost.
// It never connects to a container engine or executes Dill.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/docker/docker/errdefs"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brokerapp"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

func main() {
	port := flag.String("port", "18082", "localhost port")
	withAuth := flag.Bool("auth", false, "enable disposable admin login (fixture-only-not-a-secret)")
	syntheticStaging := flag.Bool("synthetic-staging", false, "enable disposable fake local snapshot staging fixture")
	syntheticWebhooks := flag.Bool("synthetic-webhooks", false, "enable disposable webhook management fixture; never sends HTTP or runs actions")
	syntheticSecrets := flag.Bool("synthetic-secrets", false, "enable reference-only broker UI fixtures; requires --auth; never acquires values or deploys")
	syntheticManaged := flag.Bool("synthetic-managed-secrets", false, "enable the managed secrets panel over a fixed Dill reply; requires --auth; never acquires values or deploys")
	syntheticRemote := flag.Bool("synthetic-remote", false, "enable the remote host pages over synthetic hosts; requires --auth; GET only, never connects anywhere")
	syntheticBackup := flag.String("synthetic-backup", "", "synthetic Backup settings: ok, failing (runs answer busy, then failed) or unreadable; requires --auth; never touches a real destination")
	bigStack := flag.Bool("synthetic-big-stack", false, "add a synthetic 46-container stack with failing containers and a failed single-container stack")
	scenario := flag.String("scenario", "", "inventory scenario: clear, busy, unavailable or many (default: the standard four containers)")
	auditState := flag.String("audit-state", "ok", "synthetic audit log state: ok, near-full or unavailable (requires --auth)")
	syntheticDeployed := flag.Bool("synthetic-deployed", false, "serve synthetic deployed-revision markers and container restart counts; requires --auth; never deploys")
	syntheticActivity := flag.Bool("synthetic-activity", false, "serve synthetic Activity records for every source; requires --auth; never contacts anything")
	activityMode := flag.String("activity-mode", "full", "with --synthetic-activity: full, history-off (local attempt history off) or unreadable (ledger and request ledger unreadable)")
	flag.Parse()
	if *syntheticActivity {
		*withAuth = true
		*syntheticRemote = true
		if *activityMode != "full" && *activityMode != "history-off" && *activityMode != "unreadable" {
			log.Fatal("unknown --activity-mode")
		}
	}
	if *syntheticDeployed {
		*withAuth = true
	}
	if *syntheticRemote {
		*withAuth = true
	}
	if *syntheticManaged {
		*withAuth = true
	}
	if *syntheticSecrets && !*withAuth {
		log.Fatal("synthetic secrets requires --auth")
	}
	dir, err := os.MkdirTemp("", "brine-ui-fixture-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		log.Fatal(err)
	}
	st, err := store.NewFSStore(dir)
	if err != nil {
		log.Fatal(err)
	}
	rs, err := store.NewFSRecipeStore(dir)
	if err != nil {
		log.Fatal(err)
	}
	for _, name := range []string{"observability", "media", "homepage"} {
		pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nconfig {\n  name = %q\n  engine = \"docker\"\n}\n", name)
		if _, err := st.Create(name, pkl); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticDeployed {
		for _, name := range deployedStacks {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.22.0#/dill.pkl\"\n\nconfig {\n  name = %q\n  engine = \"docker\"\n}\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticActivity {
		for _, name := range activityStacks {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nconfig {\n  name = %q\n  engine = \"docker\"\n}\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	var bigContainers []engine.ContainerInfo
	if *bigStack {
		for _, name := range []string{"ingest", "sandbox"} {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nconfig {\n  name = %q\n  engine = \"docker\"\n}\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
		bigContainers = syntheticBigStack()
	}
	// Existing local nested module for editor browsing checks.
	moduleDir := filepath.Join(dir, "stacks", "observability", "modules")
	if err := os.Mkdir(moduleDir, 0700); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "settings & local.pkl"), []byte("value = 1\n"), 0600); err != nil {
		log.Fatal(err)
	}
	// Exercise receiver-incompatible filenames through the real preview handler.
	if err := os.WriteFile(filepath.Join(dir, "stacks", "media", "<unsafe>.txt"), []byte("fixture"), 0600); err != nil {
		log.Fatal(err)
	}
	fixtureStacks := &fixtureStore{StackStore: st, LocalEditorWorkspace: st}
	if *syntheticActivity {
		fixtureStacks.activity = newActivityFixture(*activityMode)
	}
	eng := &fixtureEngine{scenario: *scenario, extra: bigContainers, restarts: *syntheticDeployed}
	// Serve one populated stack inventory through the real read-only handler.
	// The stub cannot invoke Dill or contact an engine; all other invocations fail.
	homepage, err := st.Get("homepage")
	if err != nil {
		log.Fatal(err)
	}
	stub := filepath.Join(dir, "fixture-dill")
	ingestJSON := filepath.Join(dir, "ingest-ps.json")
	if *bigStack {
		var ps []map[string]any
		for _, c := range bigContainers {
			if c.Stack == "ingest" {
				ps = append(ps, map[string]any{"id": c.ID, "name": c.Name, "state": c.State, "status": c.Status, "image": c.Image, "ports": c.Ports})
			}
		}
		raw, err := json.Marshal(ps)
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(ingestJSON, raw, 0600); err != nil {
			log.Fatal(err)
		}
	}
	if err := os.WriteFile(stub, []byte(`#!/bin/sh
if [ "$1" = secrets ]; then
printf '%s\n' '{"contract":"dill.secrets/1","secrets":[{"name":"api-token","uid":0,"gid":0,"mode":"0400","status":"missing","managed":false},{"name":"db-password","uid":0,"gid":0,"mode":"0400","status":"present","managed":true}]}'
exit 0
fi
if [ "${9}" = plan ] && [ "$4" = homepage ]; then
printf '%s\n' '{"hooks":[{"phase":"beforeUp","job":"migrate","services":["fixture-web"]},{"phase":"beforeUp","job":"seed","services":["fixture-web"],"manual":true}],"changes":[{"service":"fixture-web","kind":"recreate","diffs":[{"field":"image","before":"example/web:1","after":"example/web:2"}]}]}'
exit 0
fi
if [ "${9}" = validate ] && [ "$4" = homepage ]; then
# Synthetic evaluator failure with the optional per-line diagnostics (Dill after umayr/dill#250).
printf '%s\n' '{"valid":false,"kind":"evaluator_failure","error":"Type mismatch: expected String, got Int <b>not markup</b>","diagnostics":[{"file":"compose.pkl","line":5,"message":"Type mismatch on `+"`engine`"+`"},{"file":"compose.pkl","line":3,"message":"referenced from here: config"},{"file":"modules/shared.pkl","line":2,"message":"referenced from here: <img src=x onerror=window.injected=true>"}]}'
exit 0
fi
[ "${9}" = ps ] || exit 1
case "$4" in
homepage) printf '%s\n' '[{"id":"fixture-web","name":"fixture-web","state":"running"},{"id":"fixture-worker","name":"fixture-worker","state":"exited"}]';;
ingest) [ -f '`+ingestJSON+`' ] && cat '`+ingestJSON+`' || exit 1;;
*) exit 1;;
esac
`), 0700); err != nil {
		log.Fatal(err)
	}
	runner := dill.New(stub)
	runner.Engine = "docker"
	runner.Socket = filepath.Join(dir, "unused.sock")
	runner.ResolveStack = func(path string) (string, error) {
		if path == homepage.PklPath {
			return "homepage", nil
		}
		if *bigStack {
			if ingest, err := st.Get("ingest"); err == nil && path == ingest.PklPath {
				return "ingest", nil
			}
		}
		return "", fmt.Errorf("no synthetic inventory for this stack")
	}
	variables, err := configvars.New(dir, fixtureStacks)
	if err != nil {
		log.Fatal(err)
	}
	for _, item := range []struct{ stack, name, value string }{
		{"", "APP_DOMAIN", "example.test"}, {"", "TIMEZONE", "UTC"},
		{"homepage", "APP_DOMAIN", "homepage.example.test"},
	} {
		if err := variables.Set(item.stack, item.name, item.value, false); err != nil {
			log.Fatal(err)
		}
	}
	runner.Variables = variables
	if *syntheticDeployed {
		// Admit source-history reads; nothing here can write.
		runner.CheckSourceProtection = func(string) error { return nil }
		runner.BeforeLegacyAction = func(context.Context, string) error { return nil }
		runner.Coordinator.CheckAdmission = func(string) error { return nil }
	}
	if *syntheticStaging || *syntheticWebhooks || *syntheticBackup != "" {
		*withAuth = true
	}
	ag := agent.NewLocalAgent(eng, runner)
	gr := git.New()
	authn, err := auth.New(auth.Config{NoAuth: !*withAuth, User: "admin", Password: "fixture-only-not-a-secret"})
	if err != nil {
		log.Fatal(err)
	}
	r := chi.NewRouter()
	var stagingMu sync.Mutex
	var stagingBodies []json.RawMessage
	var stagingSocket string
	if *syntheticStaging {
		stagingSocket = filepath.Join(dir, "staging.sock")
		listener, err := net.Listen("unix", stagingSocket)
		if err != nil {
			log.Fatal(err)
		}
		fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/health":
				io.WriteString(w, `{"api_version":"v1","capabilities":["health","status","snapshot-staging"]}`)
			case "/v1/status":
				io.WriteString(w, `{"stack":"homepage","engine":"docker","containers":[]}`)
			case "/v1/snapshots":
				b, _ := io.ReadAll(r.Body)
				stagingMu.Lock()
				stagingBodies = append(stagingBodies, b)
				stagingMu.Unlock()
				w.WriteHeader(201)
				io.WriteString(w, `{"status":"staged","stage_id":"0123456789abcdef0123456789abcdef"}`)
			default:
				http.NotFound(w, r)
			}
		})}
		go fake.Serve(listener)
		defer fake.Close()
	}
	// Allow local login and fake snapshot staging, but never lifecycle mutations.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loginOnly := *withAuth && r.Method == http.MethodPost && (r.URL.Path == "/login" || r.URL.Path == "/logout")
			stagingOnly := *syntheticStaging && r.Method == http.MethodPost && (r.URL.Path == "/web/stacks/homepage/staging/prepare" || r.URL.Path == "/web/stacks/homepage/staging/confirm")
			hooksOnly := *syntheticWebhooks && strings.HasPrefix(r.URL.Path, "/api/webhooks/")
			backupOnly := *syntheticBackup != "" && r.Method == http.MethodPost && r.URL.Path == "/settings/backup/run"
			referencesOnly := *syntheticSecrets && r.Method == http.MethodPost && r.URL.Path == "/stacks/homepage/secrets"
			bindingsOnly := *syntheticManaged && r.Method == http.MethodPost && r.URL.Path == "/stacks/homepage/managed-secrets"
			// Validation changes nothing; the synthetic Dill stub reports diagnostics for homepage.
			validateOnly := r.Method == http.MethodPost && r.URL.Path == "/web/stacks/homepage/validate"
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !validateOnly && !loginOnly && !stagingOnly && !referencesOnly && !bindingsOnly && !hooksOnly && !backupOnly {
				http.Error(w, "fixture is read-only", http.StatusMethodNotAllowed)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Use(authn.Middleware)
	if *syntheticStaging {
		r.Get("/fixture-staging-audit", func(w http.ResponseWriter, r *http.Request) {
			stagingMu.Lock()
			defer stagingMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(stagingBodies)
		})
	}
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)
	timeouts := httpx.Timeouts{Default: 30 * time.Second, Lifecycle: 30 * time.Second}
	webHandler := web.New(ag, fixtureStacks, rs, gr, "docker", true, authn, 30*time.Second)
	if *syntheticSecrets {
		if err := brokerapp.Initialize(dir); err != nil {
			log.Fatal(err)
		}
		scope := secretbroker.Scope{RegistrationID: strings.Repeat("a", 32), StackName: "homepage", TargetRegistration: "local"}
		policy := brokerapp.Policy{Version: 1, Providers: secrets.Config{Version: 1, Connections: map[string]secrets.ConnectionConfig{
			"vault":     {Vault: &secrets.VaultConfig{Endpoint: "https://vault.example.invalid", Mount: "secret", PathPrefix: "apps", TokenFile: secrets.FileRef{Path: "/operator/private-vault-token"}}},
			"infisical": {Infisical: &secrets.InfisicalConfig{Endpoint: "https://infisical.example.invalid", ProjectID: "demo", Environment: "production", Folder: "/apps", ClientIDFile: secrets.FileRef{Path: "/operator/private-client-id"}, ClientSecretFile: secrets.FileRef{Path: "/operator/private-client-secret"}}},
			"files":     {Files: &secrets.FilesConfig{Sources: map[string]secrets.FileRef{"database-password": {Path: "/operator/private-file"}}}},
		}}, Registrations: []brokerapp.Registration{{Scope: scope, Connections: []string{"vault", "infisical", "files"}}}}
		raw, err := json.Marshal(policy)
		if err != nil {
			log.Fatal(err)
		}
		path := filepath.Join(dir, "broker-policy.json")
		if os.WriteFile(path, raw, 0600) != nil {
			log.Fatal("fixture policy unavailable")
		}
		service, err := brokerapp.Open(dir, path)
		if err != nil {
			log.Fatal(err)
		}
		defer service.Close()
		webHandler.EnableBroker(service)
	}
	if *syntheticManaged {
		manager := secretfiles.NewManager(secretfiles.NewStore(dir, fixtureStacks))
		manager.Providers = fixtureProviders{}
		if err := manager.Store.Set("homepage", "db-password", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "apps/homepage", Key: "password"}); err != nil {
			log.Fatal(err)
		}
		webHandler.EnableSecrets(manager, secretfiles.Local{Runner: runner, Dir: secretfiles.DefaultDir})
	}
	if *syntheticStaging {
		cfg := config.Default()
		cfg.StagingSocket = stagingSocket
		cfg.StagingIdentity = "fixture-target"
		webHandler.EnableLocalStaging(cfg)
		defer webHandler.CloseStaging()
	}
	if *syntheticWebhooks {
		svc, err := enableFixtureWebhooks(webHandler, dir)
		if err != nil {
			log.Fatal(err)
		}
		defer svc.Close()
	}
	if *syntheticBackup != "" {
		fb, err := newFixtureBackup(*syntheticBackup)
		if err != nil {
			log.Fatal(err)
		}
		webHandler.EnableBackup(fb)
	}
	if *withAuth {
		auditLog, err := seedFixtureAudit(dir, *auditState)
		if err != nil {
			log.Fatal(err)
		}
		webHandler.EnableAudit(auditLog)
	}
	if *syntheticDeployed {
		stacks := newFixtureDeployed()
		webHandler.EnableLocalAttemptHistory(fixtureLedger{stacks: stacks, now: time.Now().UTC()})
		webHandler.EnableSyntheticSourceHistory(fixtureSource{stacks: stacks}, fixtureSource{stacks: stacks})
	}
	if *syntheticActivity {
		if *activityMode != "history-off" {
			webHandler.EnableLocalAttemptHistory(fixtureStacks.activity.ledger(time.Now().UTC()))
		}
		stop, err := fixtureStacks.activity.enableWebhooks(webHandler, dir)
		if err != nil {
			log.Fatal(err)
		}
		defer stop()
	}
	api.Mount(r, ag, fixtureStacks, rs, gr, "docker", timeouts, 30*time.Second)
	web.Mount(r, webHandler, timeouts)
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", *port))
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("read-only UI fixtures at http://%s (temporary data: %s)", listener.Addr(), dir)
	var root http.Handler = r
	if *syntheticRemote {
		root, err = enableFixtureRemote(authn, webHandler, r)
		if err != nil {
			log.Fatal(err)
		}
	}
	server := &http.Server{Handler: root, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); _ = server.Close() }()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Print(err)
	}
}

type fixtureStore struct {
	store.StackStore
	store.LocalEditorWorkspace
	activity *activityFixture
}

func (*fixtureStore) timestamp(stack *store.Stack) *store.Stack {
	stack.CreatedAt = time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	stack.UpdatedAt = stack.CreatedAt
	return stack
}
func (s *fixtureStore) Get(name string) (*store.Stack, error) {
	stack, err := s.StackStore.Get(name)
	if err != nil {
		return nil, err
	}
	// A synthetic Git-backed view exercises Git panel controls without a remote.
	if name == "media" {
		stack.Git = &store.GitSource{URL: "https://example.invalid/fixture.git", Branch: "main"}
	}
	return s.activity.policy(s.timestamp(stack)), nil
}
func (s *fixtureStore) List() ([]*store.Stack, error) {
	stacks, err := s.StackStore.List()
	for _, stack := range stacks {
		s.activity.policy(s.timestamp(stack))
	}
	return stacks, err
}

type fixtureEngine struct {
	restarts bool
	scenario string
	extra    []engine.ContainerInfo
}

// syntheticBigStack returns a 46-container "ingest" stack (some failing) and a "sandbox"
// stack whose only container exited with an error.
func syntheticBigStack() []engine.ContainerInfo {
	var out []engine.ContainerInfo
	add := func(stack, service string, n int, image string, state, status string) {
		for i := 1; i <= n; i++ {
			name := fmt.Sprintf("%s-%s-%d", stack, service, i)
			out = append(out, engine.ContainerInfo{
				ID: fmt.Sprintf("%02x%030x", len(out)+16, len(out)+1), Name: name, Image: image, State: state, Status: status,
				Stack: stack, Labels: map[string]string{"dill.stack": stack, "dill.service": service},
			})
		}
	}
	add("ingest", "worker", 28, "registry.example.test/worker:2.4", "running", "Up 3 hours")
	add("ingest", "worker", 1, "registry.example.test/worker:2.4", "exited", "Exited (1) 12 minutes ago")
	add("ingest", "worker", 1, "registry.example.test/worker:2.4", "restarting", "Restarting (137) 8 seconds ago")
	add("ingest", "api", 6, "registry.example.test/api:2.4", "running", "Up 3 hours")
	add("ingest", "scheduler", 1, "registry.example.test/scheduler:2.4", "running", "Up 3 hours")
	add("ingest", "proxy", 2, "nginx:1.27", "running", "Up 3 hours")
	add("ingest", "redis", 1, "redis:7", "running", "Up 3 hours")
	add("ingest", "db", 1, "postgres:17", "running", "Up 3 hours")
	add("ingest", "migrate", 1, "registry.example.test/api:2.4", "exited", "Exited (0) 3 hours ago")
	add("ingest", "exporter", 4, "prom/node-exporter:v1.8", "running", "Up 3 hours")
	add("sandbox", "db", 1, "postgres:17", "exited", "Exited (1) 40 minutes ago")
	// Distinct, stable worker names after the exited/restarting copies above.
	seen := map[string]int{}
	for i := range out {
		key := out[i].Stack + out[i].Labels["dill.service"]
		seen[key]++
		out[i].Name = fmt.Sprintf("%s-%s-%d", out[i].Stack, out[i].Labels["dill.service"], seen[key])
	}
	return out
}

var containers = []engine.ContainerInfo{
	{ID: "a1111111111111111111111111111111", Name: "grafana", Image: "grafana/grafana:11.4", State: "running", Status: "Up 3 days", Ports: []string{"3000:3000"}, Stack: "observability", Labels: map[string]string{"dill.stack": "observability"}},
	{ID: "b2222222222222222222222222222222", Name: "prometheus", Image: "prom/prometheus:v3.0", State: "running", Status: "Up 3 days", Ports: []string{"9090:9090"}, Stack: "observability", Labels: map[string]string{"dill.stack": "observability"}},
	{ID: "c3333333333333333333333333333333", Name: "jellyfin", Image: "jellyfin/jellyfin:10.10", State: "exited", Status: "Exited (0) 2 hours ago", Stack: "media", Labels: map[string]string{"dill.stack": "media"}},
	{ID: "d4444444444444444444444444444444", Name: "homepage", Image: "ghcr.io/gethomepage/homepage:latest", State: "running", Status: "Up 1 day", Ports: []string{"8080:3000"}, Stack: "homepage", Labels: map[string]string{"dill.stack": "homepage"}},
}

// scenarioContainers returns the synthetic inventory for the dashboard and list
// scenarios. The default keeps the standard four containers every other spec uses.
func scenarioContainers(scenario string) []engine.ContainerInfo {
	unhealthy := "unhealthy"
	managed := func(id, name, stack, state, status string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id + strings.Repeat("0", 32-len(id)), Name: name, Image: "example/" + name + ":1", State: state, Status: status, Stack: stack, Labels: map[string]string{"dill.stack": stack}}
	}
	loose := func(id, name, state, status string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id + strings.Repeat("0", 32-len(id)), Name: name, Image: "example/" + name + ":1", State: state, Status: status}
	}
	switch scenario {
	case "clear":
		out := append([]engine.ContainerInfo(nil), containers...)
		out[2].State, out[2].Status = "running", "Up 2 hours"
		return out
	case "busy":
		loki := managed("e5", "loki", "observability", "running", "Up 3 days (unhealthy)")
		loki.HealthStatus = &unhealthy
		worker := loose("f6", "worker", "running", "Up 1 hour (unhealthy)")
		worker.HealthStatus = &unhealthy
		return []engine.ContainerInfo{
			containers[0],
			managed("b2", "prometheus", "observability", "exited", "Exited (137) 18 minutes ago"),
			loki,
			managed("c3", "jellyfin", "media", "exited", "Exited (0) 2 hours ago"),
			managed("c4", "sonarr", "media", "restarting", "Restarting (1) 5 seconds ago"),
			containers[3],
			loose("a1", "adhoc-job", "exited", "Exited (0) 4 hours ago"),
			loose("a2", "old-cron", "exited", "Exited (1) 3 days ago"),
			loose("a3", "scratch", "dead", "Dead"),
			loose("a4", "mystery", "exited", "Exited"),
			loose("a5", "edge", "unknown", "Engine did not report a state"),
			worker,
			loose("a6", "queue", "restarting", "Restarting (2) 9 seconds ago"),
		}
	case "many":
		out := make([]engine.ContainerInfo, 0, 60)
		for i := 1; i <= 55; i++ {
			out = append(out, loose(fmt.Sprintf("%02x", i), fmt.Sprintf("svc-%02d", i), "running", "Up 3 days"))
		}
		out = append(out, loose("c1", "job-a", "exited", "Exited (0) 1 hour ago"), loose("c2", "job-b", "exited", "Exited (0) 2 hours ago"),
			loose("c3", "job-c", "exited", "Exited (0) 3 hours ago"), loose("d1", "crashed-a", "exited", "Exited (1) 1 hour ago"), loose("d2", "crashed-b", "exited", "Exited (2) 2 hours ago"))
		return out
	}
	return containers
}

// all is the scenario inventory plus any synthetic big-stack containers.
func (f *fixtureEngine) all() []engine.ContainerInfo {
	return append(append([]engine.ContainerInfo(nil), scenarioContainers(f.scenario)...), f.extra...)
}

func (f *fixtureEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	if f.scenario == "unavailable" {
		return nil, fmt.Errorf("fixture engine unavailable")
	}
	return f.all(), nil
}
func (f *fixtureEngine) InspectContainer(_ context.Context, id string) (*engine.ContainerInfo, error) {
	for _, c := range f.all() {
		if c.ID == id || c.Name == id {
			switch c.Name {
			case "grafana":
				c.Networks = []engine.NetworkAttachment{{Name: "fixture-net", IPv4: "192.0.2.20", IPv6: "2001:db8::20"}}
				c.Mounts = []engine.MountAttachment{{Destination: "/var/lib/grafana", Type: "volume", Volume: "fixture-data", Writable: true}}
			case "prometheus":
				c.Networks = []engine.NetworkAttachment{}
				c.Mounts = []engine.MountAttachment{}
			}
			return &c, nil
		}
	}
	return nil, errdefs.NotFound(fmt.Errorf("fixture container not found"))
}
func (*fixtureEngine) ReadResourceInventory(context.Context) engine.ResourceInventory {
	flagged, notFlagged := true, false
	return engine.ResourceInventory{
		Networks: []engine.NetworkResource{
			{ID: "a1111111111111111111111111111111", Name: "fixture-net", Driver: "bridge", Scope: "local", Containers: []string{"grafana"}, Subnets: []string{"192.0.2.0/24"}, UnusedCandidate: &notFlagged},
		},
		Volumes: []engine.VolumeResource{
			{Name: "fixture-data", Driver: "local", Scope: "local", Containers: []string{"grafana"}, UnusedCandidate: &notFlagged},
			{Name: "fixture-unused", Driver: "local", Scope: "local", UnusedCandidate: &flagged},
			{Name: "fixture-unknown", Driver: "local", Scope: "local"},
		},
	}
}

func (f *fixtureEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	if f.scenario == "unavailable" {
		return nil, fmt.Errorf("fixture engine unavailable")
	}
	created := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	return []engine.ImageInfo{{ID: "sha256:aaaaaaaaaaaaaaaa", Tags: []string{"grafana/grafana:11.4"}, Size: 425000000, Created: created}, {ID: "sha256:bbbbbbbbbbbbbbbb", Tags: []string{"prom/prometheus:v3.0"}, Size: 285000000, Created: created}, {ID: "sha256:cccccccccccccccc", Tags: []string{"jellyfin/jellyfin:10.10"}, Size: 510000000, Created: created}}, nil
}
func (*fixtureEngine) ContainerLogs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("2025-01-15T12:00:00Z service started\n2025-01-15T12:00:01Z ready\n")), nil
}
func (*fixtureEngine) StartContainer(context.Context, string) error {
	return fmt.Errorf("fixture is read-only")
}
func (*fixtureEngine) StopContainer(context.Context, string) error {
	return fmt.Errorf("fixture is read-only")
}
func (*fixtureEngine) RestartContainer(context.Context, string) error {
	return fmt.Errorf("fixture is read-only")
}
func (*fixtureEngine) PullImage(context.Context, string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("fixture is read-only")
}

// The fixture offers registry credentials, as the local engine does. The browser
// test answers the pull itself, so nothing is ever pulled.
func (*fixtureEngine) PullImageWithRegistryCredentials(context.Context, string, engine.RegistryPullCredentials) (io.ReadCloser, error) {
	return nil, errors.New("the fixture pulls nothing")
}
func (*fixtureEngine) RemoveImage(context.Context, string, bool) error {
	return fmt.Errorf("fixture is read-only")
}
func (*fixtureEngine) Close() error { return nil }
