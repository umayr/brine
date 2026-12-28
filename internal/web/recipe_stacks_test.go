package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/testutil"
)

func recipeRig(t *testing.T) *deployRig {
	t.Helper()
	r, _ := newLocalDeployRig(t)
	blocks := testutil.Recipes(t, "")
	r.handler.Recipes, r.handler.Engine = blocks, "docker"
	return r
}

func postgresForm(stack string) url.Values {
	return url.Values{"stack": {stack}, "port": {"5433"}, "dataVolume": {"pgdata"}, "password": {"pg-password"}}
}

func TestRecipePagesListAndDrawForms(t *testing.T) {
	t.Parallel()
	r := recipeRig(t)
	for path, wants := range map[string][]string{
		"/recipes":                    {"Building blocks", "/recipes/simple-web-service/edit"},
		"/stacks/new":                 {`data-form="/web/recipe-stacks/postgres"`, `data-form="/web/recipe-stacks/redis"`, `data-form="/web/recipe-stacks/web"`},
		"/web/recipe-stacks/postgres": {`hx-post="/web/recipe-stacks/postgres"`, `name="password" class="ui-input ui-mono" required`, `value="pg-password"`, `value="5432"`, `name="stack" value="postgres"`},
	} {
		w := r.do("GET", path, r.session, nil)
		for _, want := range wants {
			if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s lacks %q (%d)", path, want, w.Code)
			}
		}
	}
	if w := r.do("GET", "/web/recipe-stacks/none", r.session, nil); w.Code != 404 {
		t.Errorf("unknown recipe: %d", w.Code)
	}
}

func TestRecipeCreatesAStackAndDeploysNothing(t *testing.T) {
	t.Parallel()
	r := recipeRig(t)
	w := r.post("/web/recipe-stacks/postgres", postgresForm("pg"))
	if w.Code != 200 || w.Header().Get("HX-Redirect") != "/stacks/synthetic/pg?secret=pg-password" {
		t.Fatalf("%d %q %s", w.Code, w.Header().Get("HX-Redirect"), w.Body.String())
	}
	main, _ := r.store.ReadFile("pg", "main.pkl")
	inputs, _ := r.store.ReadFile("pg", "inputs.pkl")
	if !strings.Contains(main, `name = "pg"`) || !strings.Contains(inputs, "port: Int = 5433\n") || !strings.Contains(inputs, `password: String = "pg-password"`) {
		t.Fatalf("main:\n%s\ninputs:\n%s", main, inputs)
	}
	if r.host.Applies != 0 || r.host.Uploads != 0 || len(r.host.PlanReqs) != 0 {
		t.Fatalf("something was deployed: %d planned, %d applied", len(r.host.PlanReqs), r.host.Applies)
	}
	page := r.page("/stacks/synthetic/pg?secret=pg-password&secret=%3Cscript%3E")
	if !strings.Contains(page, `1 secret missing</span>`) || !strings.Contains(page, `<span class="ui-mono">pg-password</span>`) || strings.Contains(page, "<script>,") {
		t.Fatalf("stack page: %s", page)
	}
	if strings.Contains(r.page("/stacks/synthetic/pg"), "secret missing") {
		t.Fatal("the note shows without a secret to name")
	}
	plain := r.page("/stacks/synthetic/pg/edit")
	// Update pulls images on the stack's page, so the editor's button is Save.
	if !strings.Contains(plain, "<span>Save</span>") || strings.Contains(plain, "<span>Update</span>") {
		t.Fatal("the editor does not call saving Save")
	}

	// The same name again is refused, and the stack keeps what it had.
	again := postgresForm("pg")
	again.Set("port", "6000")
	w = r.post("/web/recipe-stacks/postgres", again)
	if w.Header().Get("HX-Redirect") != "" || !strings.Contains(w.Body.String(), "already exists") {
		t.Fatalf("existing: %d %s", w.Code, w.Body.String())
	}
	if now, _ := r.store.ReadFile("pg", "inputs.pkl"); now != inputs {
		t.Fatalf("overwritten: %s", now)
	}
	// An existing stack made any other way is refused too.
	if w = r.post("/web/recipe-stacks/postgres", postgresForm("web")); !strings.Contains(w.Body.String(), "already exists") {
		t.Fatalf("existing: %s", w.Body.String())
	}
}

func TestRecipeCreateRefusals(t *testing.T) {
	t.Parallel()
	r := recipeRig(t)
	refused := func(name string, header map[string]string, form url.Values, status int, says string) {
		t.Helper()
		w := r.do("POST", "/web/recipe-stacks/postgres", header, form)
		if w.Code != status || !strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(says)) || w.Header().Get("HX-Redirect") != "" && status == 200 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if stacks, _ := r.store.List(); len(stacks) != 1 {
			t.Fatalf("%s: a stack was created", name)
		}
	}
	form := postgresForm("pg")
	refused("signed out", nil, form, 401, "authentication required")
	refused("no CSRF token", map[string]string{"Cookie": r.session["Cookie"]}, form, 403, "CSRF")
	refused("wrong CSRF token", map[string]string{"Cookie": r.session["Cookie"], "X-CSRF-Token": "nope"}, form, 403, "CSRF")
	for _, name := range []string{"", "../x", "a b", strings.Repeat("a", 65)} {
		refused("stack name "+name, r.session, postgresForm(name), 200, "stack name")
	}
	for field, value := range map[string]string{"port": "70000", "dataVolume": `\(read("env:HOME"))`, "password": "S3cret!"} {
		bad := postgresForm("pg")
		bad.Set(field, value)
		refused(field, r.session, bad, 200, "No stack was created")
	}
	missing := postgresForm("pg")
	missing.Del("password")
	refused("missing field", r.session, missing, 200, "Password secret name is required")
}

// A volume Dill made for an earlier stack of the new one's name is asked about
// at deploy, on this machine and on a paired host.
func TestRecipeStackAsksAboutLeftoverVolumes(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := recipeRig(t)
			if w := r.post("/web/recipe-stacks/postgres", postgresForm("pg")); w.Header().Get("HX-Redirect") == "" {
				t.Fatal(w.Body.String())
			}
			if target == "paired" {
				r = pairedRecipeRig(t, r)
			}
			r.host.Volumes = []*agentapi.Volume{{Name: "pg_pgdata", Stack: "pg"}, {Name: "other_data", Stack: "other"}}
			review := r.post("/web/stacks/local/pg/host/plan", url.Values{}).Body.String()
			if !strings.Contains(review, "pg_pgdata") || !strings.Contains(review, `name="take_over"`) || strings.Contains(review, "other_data") {
				t.Fatalf("review: %s", review)
			}
			id := requestID(t, review)
			if w := r.post("/web/stacks/local/pg/host/apply", url.Values{"request": {id}}); r.host.Applies != 0 {
				t.Fatalf("applied without confirmation: %s", w.Body.String())
			}
		})
	}
}

// pairedRecipeRig puts the stack made in r on a paired host.
func pairedRecipeRig(t *testing.T, r *deployRig) *deployRig {
	t.Helper()
	paired := newDeployRig(t)
	useStacks(t, paired.handler, r.store)
	paired.remake(t)
	paired.store = r.store
	testutil.OK(t, r.store.SetHost("pg", "h1"))
	return paired
}
