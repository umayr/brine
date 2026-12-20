package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/legacybroker/legacytest"
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

type migrationEngine struct {
	engine.Engine
	supported bool
	removed   string
}

// ListContainers reports one container of the stack until the fake Dill has removed it.
func (e migrationEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	if e.removed != "" {
		if _, err := os.Stat(e.removed); err != nil {
			return []engine.ContainerInfo{{Name: "demo_web", Labels: map[string]string{"dill.stack": "demo"}}}, nil
		}
	}
	return nil, nil
}

func (e migrationEngine) ListImages(context.Context) ([]engine.ImageInfo, error) { return nil, nil }

func (e migrationEngine) SecretFilesSupported(context.Context) (bool, error) { return e.supported, nil }

type migrationRig struct {
	t       *testing.T
	h       *Handler
	router  http.Handler
	cookie  *http.Cookie
	removed string
	records *legacybroker.Records
	svc     *legacybroker.State
	data    string
	secrets *secretfiles.Manager
	scope   secretbroker.Scope
	stack   string
	host    *deployHost
}

func newMigrationRig(t *testing.T, supported bool, kind secretbroker.ProviderKind) *migrationRig {
	t.Helper()
	return newMigrationRigWith(t, migrationOptions{supported: supported, kind: kind})
}

type migrationOptions struct {
	supported bool
	kind      secretbroker.ProviderKind
	stack     string
	engine    engine.Engine
}

func newMigrationRigWith(t *testing.T, o migrationOptions) *migrationRig {
	t.Helper()
	supported, kind, stackName := o.supported, o.kind, o.stack
	if stackName == "" {
		stackName = "demo"
	}
	data, err := os.MkdirTemp("", "brine-migrate-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	if data, err = filepath.EvalSymlinks(data); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(data, 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := st.Create(stackName, "config {}\n")
	if err != nil {
		t.Fatal(err)
	}
	rig := &migrationRig{t: t, removed: filepath.Join(data, "removed.log")}
	// Brine's own agent, synthetic: its plan of a down lists one removal, and
	// applying it marks the containers as removed for the engine below.
	rig.host = &deployHost{verb: "remove", actions: []string{"up", "stop", "down"}}
	// Its container carries the broker's labels, which Dill takes down only when
	// the request acknowledges them: it refuses to plan the down otherwise.
	rig.host.brokerRefuses = true
	rig.host.existing = []*agentapi.Container{{Name: "/" + stackName + "_web", Stack: stackName, Labels: map[string]string{"dill.stack": stackName, "dill.secret-enabled": "1"}}}
	rig.host.onApply = func() {
		if err := os.WriteFile(rig.removed, []byte("down\n"), 0600); err != nil {
			t.Error(err)
		}
	}
	rig.stack = stackName
	_ = stack
	rig.scope = secretbroker.Scope{RegistrationID: strings.Repeat("a", 32), StackName: stackName, TargetRegistration: "local"}
	cfg := secrets.Config{Version: 1, Connections: map[string]secrets.ConnectionConfig{"vault": {Vault: &secrets.VaultConfig{Endpoint: "https://vault.invalid", Mount: "kv", PathPrefix: "app", TokenFile: secrets.FileRef{Path: "/not-read"}}}}}
	raw, _ := json.Marshal(map[string]any{"version": 1, "providers": cfg})
	policyPath := filepath.Join(data, "policy.json")
	if err = os.WriteFile(policyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	providers, err := secretproviders.Open(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	binding := secretbroker.Binding{Name: "db-password", ConnectionID: "vault", Kind: secretbroker.ProviderVault, Vault: secretbroker.VaultRef{Path: "app/db", Property: "password", Version: 3}}
	if kind == secretbroker.ProviderLocal {
		binding = secretbroker.Binding{Name: "db-password", ConnectionID: "files", Kind: secretbroker.ProviderLocal, LocalAlias: "password"}
	}
	rig.data = data
	legacytest.Seed(t, data, rig.scope, []secretbroker.Binding{binding})
	rig.records = legacybroker.Open(data)
	if rig.svc, err = legacybroker.OpenState(data, rig.records); err != nil || rig.svc == nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.svc.Close)
	authn, err := auth.New(auth.Config{User: "admin", Password: "test-only-password"})
	if err != nil {
		t.Fatal(err)
	}
	var eng engine.Engine = migrationEngine{supported: supported, removed: rig.removed}
	if o.engine != nil {
		eng = o.engine
	}
	rig.h = New(agent.NewLocalAgent(eng, nil), st, nil, &git.Runner{Binary: "/never-executed-git"}, "docker", false, authn, time.Minute)
	rig.h.EnableLegacyBroker(rig.svc, rig.records)
	rig.secrets = secretfiles.NewManager(secretfiles.NewStore(data, st))
	rig.secrets.Providers = providers
	rig.h.EnableSecrets(rig.secrets)
	rig.secrets.Protected = rig.svc.Protected
	// As in production, the deploy service is given the secrets manager, whose
	// protected state refuses the actions that use the project.
	rig.h.EnableHostDeploys(localService(&localDir{host: rig.host}, hostdeploy.NewStore(t.TempDir()), rig.secrets))
	rig.h.EnableLocalDeploys()
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	Mount(router, rig.h, httpx.Timeouts{})
	rig.router = router
	login := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=test-only-password"))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	authn.HandleLogin(w, login)
	if w.Code != 303 {
		t.Fatal("login", w.Code)
	}
	rig.cookie = w.Result().Cookies()[0]
	return rig
}

func (r *migrationRig) do(method, path string, form url.Values, cookie bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if cookie {
		req.AddCookie(r.cookie)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.router.ServeHTTP(w, req)
	return w
}

func (r *migrationRig) csrf() string {
	r.t.Helper()
	w := r.do("GET", "/stacks/"+r.stack, nil, true)
	body := w.Body.String()
	const marker = `name="_csrf" value="`
	i := strings.Index(body, marker)
	if w.Code != 200 || i < 0 {
		r.t.Fatalf("stack page %d lacks a CSRF token", w.Code)
	}
	rest := body[i+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

func (r *migrationRig) digest() string {
	r.t.Helper()
	body := r.do("GET", "/web/stacks/"+r.stack+"/broker-migration", nil, true).Body.String()
	const marker = `name="review" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		return "none"
	}
	rest := body[i+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

func (r *migrationRig) wasRemoved() bool {
	_, err := os.Stat(r.removed)
	return err == nil
}

func TestBrokerMigrationReviewsThenRemovesAndMigrates(t *testing.T) {
	rig := newMigrationRig(t, true, secretbroker.ProviderVault)
	if page := rig.do("GET", "/stacks/demo", nil, true); !strings.Contains(page.Body.String(), "Retired secret broker") {
		t.Fatal("stack page does not offer the migration")
	}
	before := len(rig.host.planReqs)
	if plan := rig.do("POST", "/web/stacks/demo/host/plan", url.Values{"_csrf": {rig.csrf()}, "action": {"up"}}, true); !strings.Contains(plan.Body.String(), "uses the secret broker") || len(rig.host.planReqs) != before {
		t.Fatalf("a protected stack was planned: %d %s", plan.Code, plan.Body.String())
	}
	if page := rig.do("GET", "/stacks/demo", nil, true); !strings.Contains(page.Body.String(), "Migrate off the retired secret broker first") {
		t.Fatal("deploy is not disabled with the reason for a protected stack")
	}
	review := rig.do("GET", "/web/stacks/demo/broker-migration", nil, true)
	body := review.Body.String()
	for _, want := range []string{"db-password", "Vault · app/db / password · version 3", "remove container web-app", "older secret generations go away"} {
		if !strings.Contains(body, want) {
			t.Fatalf("review lacks %q: %s", want, body)
		}
	}
	// The removal is previewed as it is sent, acknowledging the labels, and both
	// forms are offered.
	for _, want := range []string{`action="/web/stacks/demo/broker/migrate"`, `action="/web/stacks/demo/broker/remove"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("review does not offer %s: %s", want, body)
		}
	}
	if last := rig.host.planReqs[len(rig.host.planReqs)-1].GetRequest(); !last.GetAllowBrokerRemoval() || last.GetAction() != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("the preview did not acknowledge the broker's labels: %v", last)
	}
	if rig.wasRemoved() || rig.host.applies != 0 {
		t.Fatal("review removed containers")
	}
	if protected, _ := rig.svc.Protected("demo"); !protected {
		t.Fatal("stack was not protected before migration")
	}
	csrf := rig.csrf()
	wrong := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {rig.digest()}, "confirm": {"dem"}}, true)
	if !strings.Contains(wrong.Body.String(), "Type the stack name exactly") || rig.wasRemoved() {
		t.Fatalf("wrong name accepted: %s", wrong.Body.String())
	}
	done := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
	if done.Code != 200 || !strings.Contains(done.Body.String(), "Migrated.") || !rig.wasRemoved() {
		t.Fatalf("migration did not finish: %d %s", done.Code, done.Body.String())
	}
	if !rig.host.applied.GetRequest().GetAllowBrokerRemoval() || rig.host.applied.GetRequest().GetAction() != agentapi.DeployAction_DEPLOY_ACTION_DOWN {
		t.Fatalf("the down did not acknowledge the broker's labels: %v", rig.host.applied.GetRequest())
	}
	snapshot, err := rig.secrets.Store.Load("demo")
	b := snapshot.Bindings["db-password"]
	if err != nil || b.Connection != "vault" || b.Kind != secrets.KindVault || b.Path != "app/db" || b.Key != "password" || b.Revision != 3 {
		t.Fatalf("binding not carried over: %+v %v", b, err)
	}
	if protected, err := rig.svc.Protected("demo"); err != nil || protected {
		t.Fatal("stack still protected after migration")
	}
	if page := rig.do("GET", "/stacks/demo", nil, true); strings.Contains(page.Body.String(), "Retired secret broker") {
		t.Fatal("stack page still offers the migration")
	}
	if !rig.records.Migrated(rig.scope.RegistrationID) {
		t.Fatal("registration still live after migration")
	}
}

// A project the host cannot evaluate is taken down by the stack's labels, as
// brokerDown sends it; the review says so and both forms bind to it.
func TestBrokerReviewSaysWhenTheDownRunsByLabels(t *testing.T) {
	rig := newMigrationRig(t, true, secretbroker.ProviderVault)
	plain := rig.digest()
	rig.host.unevaluable = true
	body := rig.do("GET", "/web/stacks/demo/broker-migration", nil, true).Body.String()
	if !strings.Contains(body, `id="broker-removal-by-labels"`) || !strings.Contains(body, "could not evaluate") {
		t.Fatalf("the review does not say the down runs by labels: %s", body)
	}
	if !strings.Contains(body, `action="/web/stacks/demo/broker/migrate"`) || !strings.Contains(body, `action="/web/stacks/demo/broker/remove"`) {
		t.Fatal("the forms are not offered")
	}
	if rig.digest() == plain {
		t.Fatal("a confirmation of the review with the project confirms the one by labels")
	}
}

func TestBrokerMigrationRefusals(t *testing.T) {
	t.Run("rootless engine keeps the stack", func(t *testing.T) {
		rig := newMigrationRig(t, false, secretbroker.ProviderVault)
		review := rig.do("GET", "/web/stacks/demo/broker-migration", nil, true)
		if !strings.Contains(review.Body.String(), "rootful engine") || strings.Contains(review.Body.String(), `action="/web/stacks/demo/broker/migrate"`) {
			t.Fatalf("rootless was offered: %s", review.Body.String())
		}
		csrf := rig.csrf()
		w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
		if rig.wasRemoved() || !strings.Contains(w.Body.String(), "Nothing was removed") {
			t.Fatalf("rootless removed: %s", w.Body.String())
		}
		if protected, _ := rig.svc.Protected("demo"); !protected {
			t.Fatal("rootless stack unprotected")
		}
	})
	t.Run("local file reference blocks", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderLocal)
		csrf := rig.csrf()
		w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
		if rig.wasRemoved() || !strings.Contains(w.Body.String(), "local file reference") {
			t.Fatalf("local reference migrated: %s", w.Body.String())
		}
	})
	t.Run("no session", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		for _, c := range []struct{ method, path string }{{"GET", "/web/stacks/demo/broker-migration"}, {"POST", "/web/stacks/demo/broker/migrate"}} {
			w := rig.do(c.method, c.path, url.Values{"confirm": {"demo"}}, false)
			if w.Code == 200 || rig.wasRemoved() {
				t.Fatalf("%s unauthenticated got %d", c.path, w.Code)
			}
		}
	})
	t.Run("missing CSRF", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"confirm": {"demo"}}, true)
		if w.Code == 200 || rig.wasRemoved() {
			t.Fatalf("no CSRF accepted: %d", w.Code)
		}
	})
	t.Run("unregistered stack", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		if _, err := rig.h.store.Create("other", "config {}\n"); err != nil {
			t.Fatal(err)
		}
		csrf := rig.csrf()
		w := rig.do("POST", "/web/stacks/other/broker/migrate", url.Values{"_csrf": {csrf}, "confirm": {"other"}}, true)
		if w.Code != 404 || rig.wasRemoved() {
			t.Fatalf("unregistered stack migrated: %d", w.Code)
		}
	})
	t.Run("unreadable records keep protection", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		csrf := rig.csrf()
		rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
		if protected, _ := rig.svc.Protected("demo"); protected {
			t.Fatal("migration did not unprotect")
		}
		dir := filepath.Dir(rig.removed)
		if err := os.WriteFile(filepath.Join(dir, "broker-migrated.json"), []byte("{broken"), 0600); err != nil {
			t.Fatal(err)
		}
		if protected, _ := rig.svc.Protected("demo"); !protected {
			t.Fatal("unreadable migration record unprotected the stack")
		}
	})
}

func TestBrokerMigrationDownErrors(t *testing.T) {
	// The agent's reported outcome decides, not the engine: containers that are
	// gone after a down that did not succeed are not a migration.
	for _, outcome := range []string{"failed", "unknown"} {
		t.Run("a down reported "+outcome+" migrates nothing though the containers are gone", func(t *testing.T) {
			rig := newMigrationRig(t, true, secretbroker.ProviderVault)
			rig.host.outcome = outcome
			w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {rig.csrf()}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
			if !rig.wasRemoved() || rig.host.applies != 1 {
				t.Fatalf("the synthetic down did not run: %d", rig.host.applies)
			}
			if strings.Contains(w.Body.String(), "Migrated.") || rig.records.Migrated(rig.scope.RegistrationID) {
				t.Fatalf("a down reported %s migrated: %s", outcome, w.Body.String())
			}
			if protected, _ := rig.svc.Protected("demo"); !protected {
				t.Fatal("stack unprotected after a down that did not succeed")
			}
		})
	}
	t.Run("a failed removal migrates nothing", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		rig.host.outcome, rig.host.onApply = "failed", nil // the containers stay
		w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {rig.csrf()}, "review": {rig.digest()}, "confirm": {"demo"}}, true)
		if !strings.Contains(w.Body.String(), "stays on the broker") || rig.records.Migrated(rig.scope.RegistrationID) {
			t.Fatalf("failed removal migrated: %s", w.Body.String())
		}
		snapshot, _ := rig.secrets.Store.Load("demo")
		if len(snapshot.Bindings) != 0 {
			t.Fatal("bindings were created before the containers were gone")
		}
		if protected, _ := rig.svc.Protected("demo"); !protected {
			t.Fatal("stack unprotected after a failed removal")
		}
	})
}

// Opt-in: BRINE_BROKER_BROWSER_MODULE names the Playwright module.
func TestBrokerMigrationBrowser(t *testing.T) {
	module := os.Getenv("BRINE_BROKER_BROWSER_MODULE")
	if module == "" {
		t.Skip("browser module not configured")
	}
	for _, scenario := range []string{"dark-1440", "light-1440", "dark-390", "light-390"} {
		t.Run(scenario, func(t *testing.T) {
			rig := newMigrationRig(t, true, secretbroker.ProviderVault)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login" {
					rig.h.auth.HandleLogin(w, r)
					return
				}
				rig.router.ServeHTTP(w, r)
			}))
			defer server.Close()
			out := filepath.Join(t.TempDir(), scenario)
			if dir := os.Getenv("BRINE_BROWSER_SHOTS"); dir != "" {
				out = filepath.Join(dir, "migration-"+scenario)
			}
			parts := strings.Split(scenario, "-")
			b, err := exec.Command("node", "../../scripts/verify-broker-migration.cjs", server.URL, parts[0], parts[1], out).CombinedOutput()
			if err != nil {
				t.Fatalf("browser: %v\n%s", err, b)
			}
			if !rig.wasRemoved() || !rig.records.Migrated(rig.scope.RegistrationID) {
				t.Fatal("the browser flow did not migrate")
			}
		})
	}
}

func TestBrokerMigrationConfirmationIsBoundToTheReview(t *testing.T) {
	rig := newMigrationRig(t, true, secretbroker.ProviderVault)
	csrf := rig.csrf()
	for _, review := range []string{"", "stale", strings.Repeat("0", 64)} {
		w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {review}, "confirm": {"demo"}}, true)
		if !strings.Contains(w.Body.String(), "review changed") || rig.wasRemoved() {
			t.Fatalf("a confirmation not tied to the shown review was accepted: %q %s", review, w.Body.String())
		}
	}
	shown := rig.digest()
	// The saved references change after the owner saw the review.
	changed := secretbroker.Binding{Name: "db-password", ConnectionID: "vault", Kind: secretbroker.ProviderVault, Vault: secretbroker.VaultRef{Path: "app/other", Property: "password", Version: 3}}
	store, err := secretbroker.Open(legacybroker.StatePath(rig.data))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Save(rig.scope, 1, "admin", []secretbroker.Binding{changed}); err != nil {
		t.Fatal(err)
	}
	w := rig.do("POST", "/web/stacks/demo/broker/migrate", url.Values{"_csrf": {csrf}, "review": {shown}, "confirm": {"demo"}}, true)
	if !strings.Contains(w.Body.String(), "review changed") || rig.wasRemoved() {
		t.Fatalf("a changed review was confirmed: %s", w.Body.String())
	}
}

func TestManagedBindingKeepsVersionZeroAsCurrent(t *testing.T) {
	v, ok := managedBinding(secretbroker.Binding{ConnectionID: "v", Kind: secretbroker.ProviderVault, Vault: secretbroker.VaultRef{Path: "a", Property: "p"}})
	if !ok || v.Revision != 0 || v.Kind != secrets.KindVault || v.Key != "p" {
		t.Fatalf("vault version zero: %+v", v)
	}
	i, ok := managedBinding(secretbroker.Binding{ConnectionID: "i", Kind: secretbroker.ProviderInfisical, Infisical: secretbroker.InfisicalRef{Folder: "/f", Key: "k"}})
	if !ok || i.Revision != 0 || i.Kind != secrets.KindInfisical {
		t.Fatalf("infisical version zero: %+v", i)
	}
	if _, ok := managedBinding(secretbroker.Binding{Kind: secretbroker.ProviderLocal}); ok {
		t.Fatal("a local reference was mapped")
	}
}
