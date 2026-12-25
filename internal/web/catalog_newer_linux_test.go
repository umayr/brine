//go:build linux

package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/snapshothistory"
)

// Accept is an ordinary edit: with Auto-Checkpoint on it keeps one revision, the
// person's, of the merged file, and says so when it cannot.
func TestAcceptingARecipeKeepsItInSourceHistory(t *testing.T) {
	i := slices.IndexFunc(catalog.Builtin(), func(a catalog.App) bool { return a.ID == "uptime-kuma" })
	app := catalog.Builtin()[i]
	old := app.Recipe + "// as it was\n"
	want := git.Lines(pkl.WithStackName(app.Recipe, "demo"))
	for _, scenario := range []string{"kept", "archive full", "file refused", "variables refused"} {
		t.Run(scenario, func(t *testing.T) {
			full := scenario == "archive full"
			limits := snapshothistory.SourceArchiveLimits{}
			if full {
				limits.Objects = 1
			}
			h, st, vault := sourceArchiveRig(t, limits)
			ctx := context.Background()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			varsData := t.TempDir()
			variables, err := configvars.New(varsData, st)
			check(err)
			h.agent.Dill().Variables = variables
			h.git = git.New()
			h.EnableCatalog(catalog.NewSources(t.TempDir(), h.git))
			check(st.SetSourceCheckpointDefault(ctx, true))
			if full {
				// The one revision there is room for.
				_, err = h.saveRecipe("demo", "compose.pkl", "value = 2\n", ruleActor)
				check(err)
			}
			check(st.WriteFile("demo", "compose.pkl", pkl.WithStackName(old, "demo")))
			stack, err := st.Get("demo")
			check(err)
			// Without the port input, it is new and asked: a variable is saved
			// while the session is held.
			check(h.catalogSources.SaveTie("demo", catalog.Tie{Stack: stack.CreatedAt, Source: catalog.BuiltinSource, App: app.ID, Recipe: old}))
			before, err := st.ReviewSource(ctx, "demo")
			check(err)

			router := chi.NewRouter()
			router.Use(h.auth.Middleware)
			router.Post("/login", h.auth.HandleLogin)
			router.Get("/token", func(w http.ResponseWriter, r *http.Request) { w.Header().Set("X-Test-CSRF", h.auth.CSRFFor(r)) })
			Mount(router, h, httpx.Timeouts{})
			var cookie *http.Cookie
			req := func(method, path string, f url.Values) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(f.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if cookie != nil {
					r.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				return w
			}
			login := req("POST", "/login", url.Values{"user": {"operator"}, "password": {"synthetic-password"}})
			if len(login.Result().Cookies()) != 1 {
				t.Fatal("login:", login.Code)
			}
			cookie = login.Result().Cookies()[0]

			page := req("GET", "/stacks/demo/recipe", nil).Body.String()
			form := url.Values{"_csrf": {req("GET", "/token", nil).Header().Get("X-Test-CSRF")}, "input_port": {"3001"}}
			for _, m := range regexp.MustCompile(`type="hidden" name="(seen|shown)" value="([^"]*)"`).FindAllStringSubmatch(page, -1) {
				form.Set(m[1], m[2])
			}
			if m := regexp.MustCompile(`(?s)<textarea[^>]*name="file"[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(page); m != nil {
				form.Set("file", html.UnescapeString(m[1]))
			}
			blocked := map[string]string{"file refused": filepath.Dir(stack.PklPath), "variables refused": filepath.Join(varsData, "config-variables")}[scenario]
			if blocked != "" {
				if os.Geteuid() == 0 {
					t.Skip("root writes in any folder")
				}
				check(os.Chmod(blocked, 0o500))
				t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
			}
			w := req("POST", "/stacks/demo/recipe/accept", form)
			if blocked != "" {
				check(os.Chmod(blocked, 0o700))
				said, saved := "The recipe was not saved.", pkl.WithStackName(old, "demo")
				if scenario == "variables refused" {
					said, saved = "The file is saved, but its variables are not.", want
				}
				got, err := st.ReadFile("demo", "compose.pkl")
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), said) || err != nil || got != saved {
					t.Fatal(w.Code, w.Body, got, err)
				}
				if values, err := variables.Values("demo"); err != nil || len(values) != 0 {
					t.Fatal("a variable was saved:", values, err)
				}
				return
			}
			location := "/stacks/demo"
			if full {
				location += "?checkpoint=not-retained"
			}
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != location {
				t.Fatal(w.Code, w.Header(), w.Body, page)
			}
			if got, err := st.ReadFile("demo", "compose.pkl"); err != nil || got != want {
				t.Fatal(got, err)
			}
			if values, err := variables.Values("demo"); err != nil || values["PORT"] != "3001" {
				t.Fatal(values, err)
			}
			after, err := st.ReviewSource(ctx, "demo")
			check(err)
			if full {
				if len(after.Revisions) != len(before.Revisions) {
					t.Fatal("kept although full:", after.Revisions)
				}
				if said := req("GET", location, nil).Body.String(); !strings.Contains(said, html.EscapeString(checkpointMissed)) {
					t.Fatal("the page does not say it:", said)
				}
				return
			}
			if len(before.Revisions) != 0 || len(after.Revisions) != 1 {
				t.Fatal(before.Revisions, after.Revisions)
			}
			kept, err := vault.Get(after.Scope, after.Revisions[0])
			check(err)
			if kept.Actor != "operator" || string(kept.Files["compose.pkl"]) != want {
				t.Fatalf("%q %q", kept.Actor, kept.Files["compose.pkl"])
			}
		})
	}
}
