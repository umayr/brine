package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

func TestVariablesRoutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st := testutil.Stacks(t, dir)
	testutil.Create(t, st, "app", "")
	v, err := configvars.New(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.Variables = v
	ag := agent.NewLocalAgent(nil, runner)
	h := newHandler(t, Deps{Agent: ag, Stacks: st, Engine: "docker"})
	router := chi.NewRouter()
	h.Mount(router)
	post := func(path string, values url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct{ path, value string }{{"/variables", "shared"}, {"/stacks/local/app/variables", "local"}} {
		w := post(tc.path, url.Values{"name": {"DOMAIN"}, "value": {tc.value}, "action": {"save"}})
		if w.Code != http.StatusSeeOther {
			t.Fatalf("save %s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	got, err := v.Effective("app")
	if err != nil || got["DILL_VAR_DOMAIN"] != "local" {
		t.Fatalf("override %v %v", got, err)
	}
	if w := post("/variables", url.Values{"name": {"REGION"}, "value": {"north"}, "action": {"save"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("shared save: %d", w.Code)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/web/stacks/local/app/variables", nil))
	for _, want := range []string{"<code>DOMAIN</code>", "local", `aria-label="Delete stack value for DOMAIN"`, "Shared: shared", "<code>REGION</code>", "north"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("Variables tab missing %q: %d %s", want, w.Code, w.Body.String())
		}
	}
	body := w.Body.String()
	if strings.Index(body, "<code>REGION</code>") >= strings.Index(body, "<code>DOMAIN</code>") {
		t.Fatal("inherited variables should precede stack variables")
	}
	if !strings.Contains(body, `aria-label="Shared value for REGION" value="north" disabled>`) {
		t.Fatal("a shared value can be changed on the stack's page")
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/variables", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "DOMAIN") || !strings.Contains(w.Body.String(), `href="/variables" aria-current="page"`) {
		t.Fatalf("shared page: %d %s", w.Code, w.Body.String())
	}
	for _, want := range []string{
		`data-confirm="Delete DOMAIN? The value is not kept. No stack loses it: each has its own value."`,
		`data-confirm="Delete REGION? The value is not kept. Stacks that lose it: app."`,
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("shared page missing %q", want)
		}
	}
	if w = post("/stacks/local/app/variables", url.Values{"name": {"invalid-name"}, "value": {"x"}, "action": {"save"}}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "name must start") || !strings.Contains(w.Body.String(), "REGION") {
		t.Fatalf("invalid stack variable: %d", w.Code)
	}
	if w = post("/stacks/local/app/variables", url.Values{"name": {"DOMAIN"}, "action": {"delete"}}); w.Code != 303 {
		t.Fatal(w.Code)
	}
	got, _ = v.Effective("app")
	if got["DILL_VAR_DOMAIN"] != "shared" {
		t.Fatal("shared fallback missing")
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/web/stacks/local/app/variables", nil))
	if !strings.Contains(w.Body.String(), `aria-label="Shared value for DOMAIN" value="shared" disabled>`) {
		t.Fatal("the shared value is not shown in place of the removed one")
	}

	// What the recipe reads and nobody set is offered, on the tab and by Validate.
	if err := st.WriteFile("app", "compose.pkl", `a = dill.variable("PORT", 8080); b = dill.required("HOST"); c = dill.variable("DOMAIN", "x")`); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/web/stacks/local/app/variables", nil))
	body = w.Body.String()
	for _, want := range []string{`data-offered="PORT"`, "Not set · default 8080", `data-offered="HOST"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("Variables tab missing %q", want)
		}
	}
	if strings.Contains(body, `data-offered="DOMAIN"`) {
		t.Fatal("a variable that is set is offered")
	}
	for edited, want := range map[string]string{
		"":                       "Variables read and not set: PORT (default 8080), HOST.",
		`x = dill.optional("Y")`: "Variables read and not set: Y.",
	} {
		w = httptest.NewRecorder()
		name := ""
		if edited != "" {
			name = "compose.pkl"
		}
		h.editor.renderValid(t.Context(), w, "app", name, edited)
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%q: %s", edited, w.Body)
		}
	}
}

func TestVariablesAuthAndCSRF(t *testing.T) {
	t.Parallel()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "test-only-password"})
	router := chi.NewRouter()
	router.Use(authn.Middleware)
	newHandler(t, Deps{Auth: authn}).Mount(router)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/variables", nil))
	if w.Code != http.StatusFound {
		t.Fatalf("unauthenticated status %d", w.Code)
	}
	form := url.Values{"user": {"admin"}, "password": {"test-only-password"}}
	login := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	login.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginResponse := httptest.NewRecorder()
	authn.HandleLogin(loginResponse, login)
	cookies := loginResponse.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login did not set session cookie")
	}
	post := httptest.NewRequest(http.MethodPost, "/variables", strings.NewReader("action=save&name=FOO&value=bar"))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(cookies[0])
	w = httptest.NewRecorder()
	router.ServeHTTP(w, post)
	if w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status %d", w.Code)
	}
}
