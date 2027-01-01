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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/docker/docker/errdefs"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/web"
)

func main() {
	port := flag.String("port", "18082", "localhost port")
	dev := flag.Bool("dev", false, "read templates and static files from the source tree on every request")
	withAuth := flag.Bool("auth", false, "enable disposable admin login (fixture-only-not-a-secret)")
	syntheticWebhooks := flag.Bool("synthetic-webhooks", false, "enable disposable webhook management fixture; never sends HTTP or runs actions")
	syntheticStackJobs := flag.Bool("synthetic-stack-jobs", false, "with --synthetic-webhooks, recipes with several, one and no jobs, and scheduled jobs and saves")
	syntheticManaged := flag.Bool("synthetic-managed-secrets", false, "enable the managed secrets panel over a fixed Dill reply; requires --auth; never acquires values or deploys")
	syntheticProviders := flag.Bool("synthetic-providers", false, "real provider service over fake Vault and Infisical servers, so connections can be added from Settings; requires --auth; never acquires values")
	syntheticBackup := flag.String("synthetic-backup", "", "synthetic Backup settings: ok, failing (runs answer busy, then failed) or unreadable; requires --auth; never touches a real destination")
	bigStack := flag.Bool("synthetic-big-stack", false, "add a synthetic 46-container stack with failing containers and a failed single-container stack")
	scenario := flag.String("scenario", "", "inventory scenario: clear, one, busy, unavailable, many, apps, ports or compose (default: the standard four containers)")
	auditState := flag.String("audit-state", "ok", "synthetic audit log state: ok or unavailable (requires --auth)")
	syntheticDeployed := flag.Bool("synthetic-deployed", false, "serve synthetic deploy records and container restart counts; requires --auth; never deploys")
	syntheticActivity := flag.Bool("synthetic-activity", false, "serve synthetic Activity records for every source; requires --auth; never contacts anything")
	localDeploys := flag.Bool("synthetic-local-deploys", false, "this machine's stacks deploy through a synthetic in-process agent, as with Brine's own agent, and a Git stack \"repo\" is added; nothing is planned or run")
	activityMode := flag.String("activity-mode", "full", "with --synthetic-activity: full or unreadable (deploy records unreadable)")
	syntheticNetworks := flag.Bool("synthetic-networks", false, "with --synthetic-local-deploys, shared networks can be made and removed, and a plan misses one until it is made")
	syntheticJobs := flag.Bool("synthetic-jobs", false, "adds stacks whose Jobs tab is answered from memory; requires --auth; nothing runs")
	syntheticRollback := flag.Bool("synthetic-rollback", false, "this machine's stacks deploy through a synthetic agent that can roll back and recover; requires --auth; an apply answers a fixed result and runs nothing")
	syntheticBoundFiles := flag.Bool("synthetic-bound-files", false, "with --synthetic-rollback, a stack \"monitoring\" deployed once whose bound files were changed since, in the fixture's own temporary data")
	syntheticVersions := flag.Bool("synthetic-versions", false, "with --synthetic-rollback, a stack \"wiki\" whose files can be saved, deployed and restored and their history cleared, in the fixture's own temporary data")
	syntheticRecipes := flag.Bool("synthetic-recipes", false, "a stack can be created from a ready-made recipe, a catalog app or a Compose file, in the fixture's own temporary data only")
	syntheticUsedBy := flag.Bool("synthetic-used-by", false, "add a stack \"monitoring\" with files that its recipe binds and imports, and its containers; nothing is evaluated")
	noStacks := flag.Bool("no-stacks", false, "start with no stacks, as a new Brine does")
	syntheticAgents := flag.Bool("synthetic-agents", false, "drafts of agents wait for a review, with fixed checks and plans; requires --auth; accepting one writes the fixture's own temporary stacks")
	syntheticFactors := flag.Bool("synthetic-factors", false, "the login can be given second factors, kept in the fixture's own temporary data; requires --auth")
	syntheticPeople := flag.Bool("synthetic-people", false, "people who signed in through a provider, whose access can be changed in the fixture's own temporary data; requires --auth; a provider of the fixture signs them in")
	flag.Parse()
	if *syntheticAgents || *syntheticFactors || *syntheticPeople {
		*withAuth = true
	}
	if *syntheticRollback || *syntheticJobs {
		*withAuth = true
	}
	if *syntheticActivity {
		*withAuth = true
		if *activityMode != "full" && *activityMode != "unreadable" {
			log.Fatal("unknown --activity-mode")
		}
	}
	if *syntheticDeployed {
		*withAuth = true
	}
	if *syntheticManaged || *syntheticProviders {
		*withAuth = true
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
	stacks = st
	rs, err := store.NewFSRecipeStore(dir)
	if err != nil {
		log.Fatal(err)
	}
	for _, name := range []string{"observability", "media", "homepage"} {
		pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
		// Its Git panel has no remote behind it.
		if name == "media" {
			_, err = createGitStack(st, name, pkl, &store.GitSource{URL: "https://example.invalid/fixture.git", Branch: "main"})
		} else {
			_, err = st.Create(name, pkl)
		}
		if err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticAgents {
		// Enough stacks for the token form to offer its filter.
		for _, name := range []string{"bakery", "brewery", "dairy", "larder", "orchard", "smokehouse"} {
			if _, err := st.Create(name, fixturePkl(name)); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticJobs {
		if _, err := createGitStack(st, gardenStack, fixturePkl(gardenStack), &store.GitSource{URL: "https://example.invalid/fixture/garden.git", Branch: "main", AutoDeploy: true}); err != nil {
			log.Fatal(err)
		}
		if _, err := createGitStack(st, lobbyStack, fixturePkl(lobbyStack), &store.GitSource{URL: "https://example.invalid/fixture/lobby.git", Branch: "main", AutoDeploy: true}); err != nil {
			log.Fatal(err)
		}
		for _, name := range append(slices.Clone(jobStacks), pantryStack, cellarStack, arcadeStack) {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticVersions {
		if _, err := st.Create(versionsStack, fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", versionsStack)); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticStackJobs {
		for _, name := range []string{"notes", "orchard", "lantern", "quarry", "meadow"} {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticDeployed {
		for _, name := range deployedStacks {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.22.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticActivity {
		for _, name := range activityStacks {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticUsedBy {
		if err := seedUsedBy(st); err != nil {
			log.Fatal(err)
		}
	}
	var bigContainers []engine.ContainerInfo
	if *bigStack {
		for _, name := range []string{"ingest", "sandbox"} {
			pkl := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", name)
			if _, err := st.Create(name, pkl); err != nil {
				log.Fatal(err)
			}
		}
		bigContainers = syntheticBigStack()
	}
	// Existing local nested module for editor browsing checks.
	moduleDir := filepath.Join(dir, "stacks", string(idOf("observability")), "modules")
	if err := os.Mkdir(moduleDir, 0700); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "settings & local.pkl"), []byte("value = 1\n"), 0600); err != nil {
		log.Fatal(err)
	}
	// A file that is not text, for the editor's download and replace panel.
	binary := make([]byte, 256)
	for i := range binary {
		binary[i] = byte(i)
	}
	if err := st.WriteFileBytes(idOf("observability"), "certs/server.p12", binary); err != nil {
		log.Fatal(err)
	}
	if err := backdate(dir); err != nil {
		log.Fatal(err)
	}
	if *syntheticJobs {
		bigContainers = append(bigContainers, arcadeContainer)
	}
	eng := &fixtureEngine{scenario: *scenario, extra: bigContainers, restarts: *syntheticDeployed, writes: *syntheticStackJobs}
	if *syntheticNetworks {
		unused := true
		eng.networks = &fixtureNetworks{made: []engine.NetworkResource{{ID: "b2222222222222222222222222222222", Name: "byhand", Driver: "bridge", Scope: "local", Containers: []string{}, UnusedCandidate: &unused}}}
	}
	if *syntheticRollback {
		eng.extra = append(append(eng.extra, setAsideContainers()...), rollbackContainers()...)
	}
	if *syntheticUsedBy {
		eng.extra = append(eng.extra, usedByContainers()...)
	}
	variables, err := configvars.New(dir, st)
	if err != nil {
		log.Fatal(err)
	}
	for _, item := range []struct{ stack, name, value string }{
		{"", "APP_DOMAIN", "example.test"}, {"", "TIMEZONE", "UTC"},
		{"homepage", "APP_DOMAIN", "homepage.example.test"},
		{"homepage", "DATABASE_CONNECTION_POOL_MAX_SIZE", "50"},
	} {
		var id store.StackID // empty for a global variable
		if item.stack != "" {
			id = idOf(item.stack)
		}
		if err := variables.Set(id, item.name, item.value, false); err != nil {
			log.Fatal(err)
		}
	}
	runner := &dill.Runner{
		Engine: "docker", Socket: filepath.Join(dir, "unused.sock"), Variables: variables,
		ResolveStack: func(path string) (store.StackID, string, error) {
			found, err := st.Get(store.StackID(filepath.Base(filepath.Dir(path))))
			if err != nil {
				return "", "", err
			}
			return found.ID, found.Name, nil
		},
	}
	jobs := map[string][]string{}
	if *withAuth {
		jobs["homepage"] = []string{"migrate", "seed"}
	}
	if *syntheticStackJobs {
		jobs = stackJobs
	}
	if runner.InProcess, err = fixtureValidateOptions(dir, jobs); err != nil {
		log.Fatal(err)
	}
	if *syntheticUsedBy {
		if err := usedByAnswers(runner.InProcess.PklPath); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticWebhooks || *syntheticBackup != "" {
		*withAuth = true
	}
	ag := agent.NewLocalAgent(eng, runner)
	gr := git.Open(dir)
	authn, err := auth.New(auth.Config{NoAuth: !*withAuth, User: "admin", Password: "fixture-only-not-a-secret"})
	if err != nil {
		log.Fatal(err)
	}
	if *syntheticFactors {
		if err := authn.EnableFactors(dir); err != nil || !authn.Factors().Kept {
			log.Fatal("the temporary folder cannot keep second factors: set TMPDIR to a private one")
		}
	}
	if *syntheticPeople {
		// A stack of plain files, which a person with Edit saves.
		if _, err := st.Create("wiki", "amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = \"wiki\"\n"); err != nil {
			log.Fatal(err)
		}
		if err := seedPeople(authn, dir, "http://127.0.0.1:"+*port); err != nil {
			log.Fatal(err)
		}
	}
	r := chi.NewRouter()
	// Allow local login, but never lifecycle mutations.
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			loginOnly := *withAuth && r.Method == http.MethodPost && (r.URL.Path == "/login" || r.URL.Path == "/logout")
			// Webhooks, and a stack's backups, change only the fixture's own files.
			hooksOnly := *syntheticWebhooks && (strings.HasPrefix(r.URL.Path, "/api/webhooks/") ||
				(strings.HasPrefix(r.URL.Path, "/web/stacks/local/homepage/backups") && r.Method == http.MethodPost) ||
				*syntheticStackJobs && r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/web/stacks/local/orchard/backups") ||
					// The switch of the warning of a stack with no backup.
					r.URL.Path == "/settings/switches/warn-no-backup"))
			// Hiding a message changes only the fixture's own file.
			hiddenOnly := *withAuth && r.Method == http.MethodPost && r.URL.Path == "/web/attention/hidden"
			backupOnly := *syntheticBackup != "" && r.Method == http.MethodPost && r.URL.Path == "/settings/backup/run"
			bindingsOnly := *syntheticManaged && r.Method == http.MethodPost && (r.URL.Path == "/stacks/local/homepage/managed-secrets" || r.URL.Path == "/stacks/local/homepage/managed-secrets/typed" ||
				strings.HasPrefix(r.URL.Path, "/stacks/local/recipe-pg-") && strings.HasSuffix(r.URL.Path, "/managed-secrets/typed"))
			// Git credentials, registry logins and alert and backup destinations go to temporary folders of the fixture.
			gitOnly := *syntheticWebhooks && r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/settings/git") || strings.HasPrefix(r.URL.Path, "/settings/registries") || strings.HasPrefix(r.URL.Path, "/settings/alerts") || strings.HasPrefix(r.URL.Path, "/settings/backup/destinations"))
			// Provider connections go to the fixture's own temporary folder.
			providersOnly := *syntheticProviders && r.Method == http.MethodPost && (r.URL.Path == "/settings/secrets" || r.URL.Path == "/settings/secrets/remove")
			// Validation changes nothing; the synthetic Dill stub reports diagnostics for homepage.
			validateOnly := r.Method == http.MethodPost && (r.URL.Path == "/web/stacks/local/homepage/validate" || r.URL.Path == "/web/stacks/local/homepage/validate/saved")
			// Planning sends nothing: it only saves a review no one applies. An
			// update's pull reaches the synthetic agent, which fetches nothing.
			planOnly := r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/web/stacks/") && (strings.HasSuffix(r.URL.Path, "/host/plan") || strings.HasSuffix(r.URL.Path, "/host/update-pull"))
			// The rollback fixture's apply answers a fixed result and runs nothing.
			applyOnly := *syntheticRollback && r.Method == http.MethodPost && (r.URL.Path == "/web/stacks/local/homepage/host/apply" || r.URL.Path == "/web/stacks/local/library/host/apply" || r.URL.Path == "/web/stacks/local/"+boundStack+"/host/apply")
			// New stacks, from a ready-made recipe or a Compose file, go to the
			// fixture's own temporary folder.
			recipeOnly := *syntheticRecipes && r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/web/recipe-stacks/") || strings.HasPrefix(r.URL.Path, "/web/catalog/") || r.URL.Path == "/web/compose" || r.URL.Path == "/web/compose/stacks" || strings.HasPrefix(r.URL.Path, "/web/compose/running") || strings.HasPrefix(r.URL.Path, "/web/compose/several") || r.URL.Path == "/settings/general/brought-in" || r.URL.Path == "/web/stacks")
			// A catalog added from the test's own repository, a stack of it edited,
			// and its newer recipe reviewed.
			recipeOnly = recipeOnly || *syntheticRecipes && (strings.HasPrefix(r.URL.Path, "/settings/catalogs") ||
				strings.HasPrefix(r.URL.Path, "/stacks/local/newer-") || strings.HasPrefix(r.URL.Path, "/web/stacks/local/newer-") && r.Method == http.MethodPut)
			// A check reaches the synthetic agent; the settings and the rule are the fixture's own.
			updatesOnly := *syntheticRollback && r.Method == http.MethodPost && (r.URL.Path == "/web/stacks/local/library/updates" || r.URL.Path == "/web/stacks/local/library/version" || strings.HasPrefix(r.URL.Path, "/web/stacks/local/library/update-rule") || r.URL.Path == "/settings/updates" || r.URL.Path == "/settings/reliability" || r.URL.Path == "/settings/foundations" || r.URL.Path == "/settings/foundations/move" || r.URL.Path == "/settings/time-zone" || r.URL.Path == "/web/stacks/local/"+photosStack+"/reliability")
			foundationsAPI := *syntheticRollback && r.Method == http.MethodPut && r.URL.Path == "/api/foundations"
			// The files and their versions are the fixture's own.
			versionsOnly := *syntheticVersions && slices.Contains([]string{"PUT /web/stacks/local/" + versionsStack, "POST /web/stacks/local/" + versionsStack + "/host/apply", "POST /stacks/local/" + versionsStack + "/restore", "POST /web/stacks/local/" + versionsStack + "/versions/clear"}, r.Method+" "+r.URL.Path)
			// Drafts and tokens are the fixture's own.
			agentsOnly := *syntheticAgents && r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/drafts/") || strings.HasPrefix(r.URL.Path, "/settings/agents") || strings.HasPrefix(r.URL.Path, "/settings/tokens"))
			// A save from content that was never there is refused, and writes nothing.
			staleOnly := r.Method == http.MethodPut && r.URL.Path == "/web/stacks/local/observability" && r.PostFormValue("base") == strings.Repeat("0", 64)
			// The synthetic agent's images are removed only in its answer.
			diskOnly := *localDeploys && r.Method == http.MethodPost && r.URL.Path == "/web/disk/remove"
			// Saving logs reads them.
			logsOnly := r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/web/stacks/") && strings.HasSuffix(r.URL.Path, "/logs/save")
			// Its files are in memory, and the setting is the fixture's own.
			filesOnly := *localDeploys && r.Method == http.MethodPost && (r.URL.Path == "/settings/files" || strings.HasPrefix(r.URL.Path, "/web/stacks/local/homepage/data"))
			// Plain files of one stack, which the colours spec uploads and saves.
			colourOnly := *localDeploys && (r.Method == http.MethodPost && r.URL.Path == "/web/stacks/local/observability/files/upload" ||
				r.Method == http.MethodPut && r.URL.Path == "/web/stacks/local/observability")
			// Networks are only kept in the fixture's memory.
			jobsOnly := *syntheticJobs && r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/web/stacks/local/"+jobsStack+"/job-tab/") ||
				strings.HasPrefix(r.URL.Path, "/web/stacks/local/"+jobsStack+"/save-tab/"))
			// Choosing what to do about a held request, and cancelling a wait.
			heldOnly := *syntheticJobs && (r.Method == http.MethodPost && slices.Contains([]string{"/web/stacks/local/" + pantryStack + "/host/apply", "/web/stacks/local/" + cellarStack + "/host/apply"}, r.URL.Path) ||
				r.Method == http.MethodDelete && slices.Contains([]string{"/api/stacks/local/" + pantryStack + "/waiting", "/api/stacks/local/" + gardenStack + "/waiting"}, r.URL.Path))
			// Asking to stop what says not now, and cancelling what waits for it.
			notNowOnly := *syntheticJobs && (r.Method == http.MethodPost && slices.Contains([]string{"/web/stacks/local/" + arcadeStack + "/host/apply", "/web/containers/" + arcadeGame + "/restart", "/web/stacks/local/" + arcadeStack + "/backups/run"}, r.URL.Path) ||
				r.Method == http.MethodDelete && slices.Contains([]string{"/api/stacks/local/" + arcadeStack, "/api/stacks/local/" + lobbyStack + "/waiting"}, r.URL.Path))
			networksOnly := *syntheticNetworks && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/web/networks")
			factorsOnly := *syntheticFactors && (r.URL.Path == "/login/factor" || r.URL.Path == "/settings/second-factor")
			// Who may reach what, a stack's files that a person with Edit saves, and a
			// person's proposals and their review, of the fixture's own stacks.
			peopleOnly := *syntheticPeople && (r.Method == http.MethodPost && (strings.HasPrefix(r.URL.Path, "/settings/people/") || strings.HasPrefix(r.URL.Path, "/drafts/") ||
				strings.HasPrefix(r.URL.Path, "/web/stacks/local/") && (strings.HasSuffix(r.URL.Path, "/propose") || strings.HasSuffix(r.URL.Path, "/propose/check") || strings.HasSuffix(r.URL.Path, "/propose/withdraw"))) ||
				r.Method == http.MethodPut && r.URL.Path == "/web/stacks/local/wiki" ||
				r.Method == http.MethodPost && r.URL.Path == "/stacks/local/wiki/variables")
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !peopleOnly && !factorsOnly && !networksOnly && !logsOnly && !filesOnly && !diskOnly && !recipeOnly && !applyOnly && !validateOnly && !planOnly && !loginOnly && !bindingsOnly && !hooksOnly && !backupOnly && !gitOnly && !providersOnly && !staleOnly && !updatesOnly && !foundationsAPI && !agentsOnly && !versionsOnly && !colourOnly && !jobsOnly && !heldOnly && !notNowOnly && !hiddenOnly {
				http.Error(w, "fixture is read-only", http.StatusMethodNotAllowed)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	r.Use(authn.Middleware)
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)
	r.Get("/login/factor", authn.HandleSignInFactor)
	r.Post("/login/factor", authn.HandleSignInFactor)
	if authn.OIDCEnabled() {
		r.Get("/login/oidc", authn.HandleSSOStart)
		r.Get(audit.SignInPath, authn.HandleSSOCallback)
	}
	r.Get("/settings/second-factor", authn.HandleFactors)
	r.Post("/settings/second-factor", authn.HandleFactors)
	timeouts := httpx.Timeouts{Default: 30 * time.Second, Lifecycle: 30 * time.Second}
	deployTimeout := 30 * time.Second
	if *syntheticDeployed {
		// rollout's deploy is seeded running and must read as in progress for as
		// long as the fixture serves, not turn stale deployTimeout+1m after start.
		deployTimeout = 24 * time.Hour
	}
	logins := registrylogin.Open(dir)
	manager := secretfiles.NewManager(secretfiles.NewStore(dir, st))
	var providerServers *fixtureProviderServers
	if *syntheticProviders {
		providerServers = newFixtureProviderServers()
		defer providerServers.close()
		providers, err := secretproviders.OpenService("", dir)
		if err != nil {
			log.Fatal(err)
		}
		manager.SetProviders(providers)
		r.Get("/fixture/providers", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(providerServers.config())
		})
	} else if *syntheticManaged {
		manager.SetProviders(fixtureProviders{})
		if err := manager.Store.Set(idOf("homepage"), "db-password", 0, "admin", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "apps/homepage", Key: "password"}); err != nil {
			log.Fatal(err)
		}
	}
	// Every stack on this machine deploys through the synthetic agent, as it does
	// through Brine's own.
	deps := deploys.Deps{Stacks: st, Dill: ag.Dill(), Git: gr, Timeout: deployTimeout, Versions: history.Open(context.Background(), dir, st, gr)}
	// The stacks the fixture starts with have their secrets, so that their pages
	// say nothing of them; the managed secrets fixture and a stack a test makes
	// still lack one.
	var serving time.Time
	lacks := func(name string) bool {
		stack, err := st.Find("", name)
		return *syntheticManaged || err == nil && stack.CreatedAt.After(serving)
	}
	var jobRuns *heldRuns
	if *syntheticJobs {
		jobRuns, deps.Standing = &heldRuns{over: map[string]bool{}}, authn
		r.Get("/fixture/held", jobRuns.set)
	}
	closeLocal, service, err := fixtureLocalDeploys(st, deps, dir, *localDeploys, *syntheticRollback, jobRuns, eng, manager, logins, lacks)
	if err != nil {
		log.Fatal(err)
	}
	defer closeLocal()
	if *syntheticBoundFiles {
		if err := fixtureBoundFiles(context.Background(), st, service, deps.Versions); err != nil {
			log.Fatal(err)
		}
	}
	if *noStacks {
		stacks, err := st.List()
		if err != nil {
			log.Fatal(err)
		}
		for _, stack := range stacks {
			if err := st.Delete(stack.ID); err != nil {
				log.Fatal(err)
			}
		}
	}
	p := brinetest.Open(dir, st, gr, service)
	pages := web.Deps{
		Agent: ag, Stacks: st, Recipes: rs, Git: gr, Auth: authn, Audit: p.Audit, Deploys: service, Secrets: manager, RegistryLogins: logins,
		Destinations: p.Destinations, Repos: p.Repos, Catalogs: p.Catalogs, Agents: p.Agents, Groups: p.Groups, Routines: p.Routines, Moves: p.Moves, Versions: p.Versions,
		RepositoryMoved: func(store.StackID) {}, DataDir: dir, Engine: "docker", Timeouts: timeouts, DeployTimeout: deployTimeout, Dev: *dev,
		Hidden: hidden.Open(filepath.Join(dir, hidden.File)),
	}
	if *syntheticWebhooks || *syntheticRollback || *scenario == "compose" && *withAuth {
		if pages.Webhooks, err = fixtureWebhooks(dir); err != nil {
			log.Fatal(err)
		}
		defer pages.Webhooks.Close()
		pages.Triggers = fixtureHookDispatcher{st}
		if *syntheticStackJobs {
			pages.Switches = switches.Open(filepath.Join(dir, switches.File), switches.Start{})
			if err := seedStackDeploys(dir); err != nil {
				log.Fatal(err)
			}
			if err := seedSchedules(service, st); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *syntheticBackup != "" {
		if pages.Backup, err = newFixtureBackup(*syntheticBackup); err != nil {
			log.Fatal(err)
		}
	}
	if *withAuth {
		if pages.Audit, err = seedFixtureAudit(dir, *auditState); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticPeople {
		p.Agents.Service.MayPropose = authn.MayPropose
		if p.Agents.Service.Dill, err = fixtureChecker(dir); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticAgents {
		if err := authn.EnablePeople(dir); err != nil {
			log.Fatal(err)
		}
		if err := authn.EnableLimitedTokens(dir); err != nil {
			log.Fatal(err)
		}
		if err := seedFixtureAgents(p.Agents.Service, dir); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticDeployed {
		if err := seedDeployed(service.Requests.Store, dir, st, variables); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticActivity {
		stop, err := activityWebhooks(&pages, dir)
		if err != nil {
			log.Fatal(err)
		}
		defer stop()
		if err := seedActivity(service.Requests.Store, dir, *activityMode); err != nil {
			log.Fatal(err)
		}
	}
	if *syntheticJobs {
		if err := seedHeld(service, st); err != nil {
			log.Fatal(err)
		}
		go service.RunWaits(context.Background())
		pages.StackJobs = newFixtureJobs(time.Now())
	}
	pages.Fleet = fleet.New(pages.Paired)
	handler, err := web.New(pages)
	p.Names.Names = handler
	if err != nil {
		log.Fatal(err)
	}
	handler.Mount(r)
	authn.SetPages(handler.Pages)
	// What a person below owner reaches is told by the route and the stack.
	if *syntheticPeople {
		authn.SetRoutes(r)
		authn.SetStacks(func(hostName, name string) (store.StackID, time.Time, error) {
			stack, err := hosts.FindStack(st, handler, hostName, name)
			if err != nil {
				return "", time.Time{}, err
			}
			return stack.ID, stack.CreatedAt, nil
		})
		authn.SetStackFiles(func(id store.StackID) (time.Time, bool, error) {
			stack, err := st.Get(id)
			if err != nil {
				return time.Time{}, false, err
			}
			return stack.CreatedAt, stack.Git != nil, nil
		})
	}
	// The API's deploys are out of reach: the guard above refuses them.
	nothing := func(context.Context, *store.Stack) error { return nil }
	answers, err := api.New(api.Deps{
		Agent: ag, Stacks: st, Recipes: rs, Git: gr, Versions: p.Versions, Timeouts: timeouts, DeployTimeout: deployTimeout, Engine: "docker",
		Fleet: pages.Fleet, Deploys: service, Words: handler.RefusalWords, DataUnknownNote: handler.DataUnknownNote, Attention: handler.Attention, Disk: service.Requests, Agents: &hosttest.DeployDir{},
		Fetch: func(context.Context, string) error { return nil }, RemoveSecretFiles: nothing, OnDeleted: nothing, Marked: service.MarkedOn,
	})
	if err != nil {
		log.Fatal(err)
	}
	answers.Mount(r)
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", *port))
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("read-only UI fixtures at http://%s (temporary data: %s)", listener.Addr(), dir)
	server := &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); _ = server.Close() }()
	serving = time.Now()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Print(err)
	}
}

// backdate says that every stack there is was made long ago, before the records
// that the fixtures seed.
func backdate(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "stacks", "*", "meta.json"))
	if err != nil {
		return err
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var meta map[string]any
		if err := json.Unmarshal(data, &meta); err != nil {
			return err
		}
		meta["created_at"], meta["updated_at"] = "2025-01-15T12:00:00Z", "2025-01-15T12:00:00Z"
		if data, err = json.Marshal(meta); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// createGitStack adds a stack from Git without its remote: only the checkout's
// folder is there.
// stacks is where the seeds below look up a stack they name.
var stacks *store.FSStore

// idOf is the ID of the stack of that name, or the name for one that is gone.
func idOf(name string) store.StackID {
	if st, err := stacks.Find("", name); err == nil {
		return st.ID
	}
	return store.StackID(name)
}

func createGitStack(st *store.FSStore, name, pkl string, src *store.GitSource) (repo string, err error) {
	if repo, err = st.RepoDir(store.StackID(name)); err != nil {
		return "", err
	}
	if err = os.MkdirAll(repo, 0o700); err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte(pkl), 0o600); err != nil {
		return "", err
	}
	_, err = st.CreateFromGit(store.StackID(name), "", name, src, "compose.pkl")
	return repo, err
}

type fixtureEngine struct {
	// writes has every container write to storage that outlives it.
	writes   bool
	restarts bool
	scenario string
	extra    []engine.ContainerInfo
	// networks is set when the fixture makes and removes them.
	networks *fixtureNetworks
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
	{ID: "d4444444444444444444444444444444", Name: "homepage", Image: "ghcr.io/gethomepage/homepage:latest", ImageID: "sha256:eeeeeeeeeeeeeeee", State: "running", Status: "Up 1 day", Ports: []string{"8080:3000"}, Stack: "homepage", Labels: map[string]string{"dill.stack": "homepage"}},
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
	case "apps":
		return appContainers()
	case "ports":
		return portContainers()
	case "compose":
		return append(append([]engine.ContainerInfo(nil), containers...), composeContainers()...)
	case "clear":
		out := append([]engine.ContainerInfo(nil), containers...)
		out[2].State, out[2].Status = "running", "Up 2 hours"
		return out
	case "one":
		out := append([]engine.ContainerInfo(nil), containers...)
		out[2].Status = "Exited (1) 2 hours ago"
		return out
	case "busy":
		loki := managed("e5", "loki", "observability", "running", "Up 3 days (unhealthy)")
		loki.HealthStatus = &unhealthy
		worker := loose("f6", "worker", "running", "Up 1 hour (unhealthy)")
		worker.HealthStatus = &unhealthy
		jellyfin := managed("c3", "jellyfin", "media", "exited", "Exited (137) 2 hours ago")
		jellyfin.Killed = engine.KilledByStop
		return []engine.ContainerInfo{
			containers[0],
			managed("b2", "prometheus", "observability", "exited", "Exited (137) 18 minutes ago"),
			loki,
			jellyfin,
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
	out := append(append([]engine.ContainerInfo(nil), scenarioContainers(f.scenario)...), f.extra...)
	for i := range out {
		// homepage's schedule comes and goes with other tests, so it writes nothing.
		out[i].WritesStorage = f.writes && out[i].Stack != "homepage"
	}
	return out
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
func (f *fixtureEngine) ReadResourceInventory(context.Context) engine.ResourceInventory {
	flagged, notFlagged := true, false
	out := engine.ResourceInventory{
		AttachmentsComplete: f.networks != nil,
		Networks: []engine.NetworkResource{
			{ID: "a1111111111111111111111111111111", Name: "fixture-net", Driver: "bridge", Scope: "local", Containers: []string{"grafana"}, Subnets: []string{"192.0.2.0/24"}, UnusedCandidate: &notFlagged},
		},
		Volumes: []engine.VolumeResource{
			{Name: "fixture-data", Driver: "local", Scope: "local", Containers: []string{"grafana"}, UnusedCandidate: &notFlagged},
			{Name: "fixture-unused", Driver: "local", Scope: "local", UnusedCandidate: &flagged},
			{Name: "fixture-unknown", Driver: "local", Scope: "local"},
		},
	}
	if f.networks != nil {
		out.Networks = append(out.Networks, f.networks.list()...)
	}
	return out
}

func (f *fixtureEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	if f.scenario == "unavailable" {
		return nil, fmt.Errorf("fixture engine unavailable")
	}
	created := time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC)
	return []engine.ImageInfo{{ID: "sha256:aaaaaaaaaaaaaaaa", Tags: []string{"grafana/grafana:11.4"}, Size: 425000000, Created: created}, {ID: "sha256:bbbbbbbbbbbbbbbb", Tags: []string{"prom/prometheus:v3.0"}, Size: 285000000, Created: created}, {ID: "sha256:cccccccccccccccc", Tags: []string{"jellyfin/jellyfin:10.10"}, Size: 510000000, Created: created}, {ID: "sha256:dddddddddddddddd", Tags: []string{"example/unused:1"}, Size: 42000000, Created: created}}, nil
}
func (*fixtureEngine) ContainerLogs(context.Context, string, bool, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("2025-01-15T12:00:00Z service started\n2025-01-15T12:00:01Z ready\n")), nil
}

// ReadTimedLogs gives each container the two lines, at its own times, so that a
// stack's logs have an order.
func (f *fixtureEngine) ReadTimedLogs(_ context.Context, id string, o engine.LogOptions) (io.ReadCloser, error) {
	n := slices.IndexFunc(f.all(), func(c engine.ContainerInfo) bool { return c.ID == id || c.Name == id })
	var out strings.Builder
	for i, text := range []string{"service started", "ready"} {
		at := time.Date(2025, 1, 15, 12, 0, i*10+max(n, 0), 0, time.UTC)
		if at.After(o.Since) && (o.Until.IsZero() || at.Before(o.Until)) {
			fmt.Fprintf(&out, "%s %s\n", at.Format(time.RFC3339Nano), text)
		}
	}
	return io.NopCloser(strings.NewReader(out.String())), nil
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
