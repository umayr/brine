package server

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// ownCatalog is a catalog of one app in a Git repository a test can change.
type ownCatalog struct {
	typedFixture
	t          *testing.T
	repo, id   string
	gitProgram string
}

const (
	firstMeta = `{"format":1,"name":"Notes","about":"","inputs":[{"name":"port","label":"Port","type":"port","variable":"PORT","default":"8080","required":true}]}`
	firstPkl  = "import \"dill:helpers\" as dill\nname = \"my-app\"\nport = dill.required(\"PORT\")\n\nimage = \"notes:1\"\n\nrestart = \"always\"\n"
	nextMeta  = `{"format":1,"name":"Notes","about":"","inputs":[{"name":"port","label":"Port","type":"port","variable":"PORT","default":"9090","required":true},` +
		`{"name":"title","label":"Title","type":"text","variable":"TITLE","default":"My notes","required":true},` +
		`{"name":"password","label":"Password","type":"secret","secret":"db-password","required":false,"generate":true}]}`
	nextPkl = "import \"dill:helpers\" as dill\nname = \"my-app\"\nport = dill.required(\"PORT\")\n\nimage = \"notes:2\"\n\nrestart = \"always\"\n\ntitle = dill.required(\"TITLE\")\n"
)

// publish commits the app and, once added, refreshes the catalog.
func (c *ownCatalog) publish(meta, pkl string) {
	c.t.Helper()
	for name, content := range map[string]string{"notes/app.json": meta, "notes/compose.pkl": pkl, "other/app.json": `{"format":1,"name":"Other","about":"","inputs":[]}`, "other/compose.pkl": `name = "other"`} {
		if content == "" {
			os.Remove(filepath.Join(c.repo, name))
			continue
		}
		os.MkdirAll(filepath.Join(c.repo, filepath.Dir(name)), 0o700)
		if err := os.WriteFile(filepath.Join(c.repo, name), []byte(content), 0o600); err != nil {
			c.t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "apps"}} {
		if out, err := exec.Command(c.gitProgram, append([]string{"-C", c.repo}, args...)...).CombinedOutput(); err != nil {
			c.t.Fatal(err, string(out))
		}
	}
	if c.id != "" {
		if _, body, header := c.post("/settings/catalogs/"+c.id+"/refresh", url.Values{"_csrf": {c.csrf}}); header.Get("HX-Redirect") == "" {
			c.t.Fatal(body)
		}
	}
}

func newOwnCatalog(t *testing.T) *ownCatalog {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	c := &ownCatalog{typedFixture: catalogServer(t), t: t, repo: t.TempDir(), gitProgram: bin}
	if out, err := exec.Command(bin, "-C", c.repo, "init", "-q", "-b", "main").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	c.publish(firstMeta, firstPkl)
	if _, body, header := c.post("/settings/catalogs", url.Values{"_csrf": {c.csrf}, "url": {c.repo}, "branch": {"main"}}); header.Get("HX-Redirect") == "" {
		t.Fatal(body)
	}
	var list struct{ Apps []struct{ Source, ID string } }
	testutil.OK(t, json.Unmarshal(request(c.s, http.MethodGet, "/api/catalog", "", bearer).Body.Bytes(), &list))
	for _, a := range list.Apps {
		if a.ID == "notes" {
			c.id = a.Source
		}
	}
	return c
}

func (c *ownCatalog) make(name string) {
	c.t.Helper()
	_, body, header := c.post("/web/catalog/"+c.id+"/notes", url.Values{"_csrf": {c.csrf}, "stack": {name}, "input_port": {"3000"}})
	if header.Get("HX-Redirect") != "/stacks/local/"+name {
		c.t.Fatal(body)
	}
}

type recipeAnswer struct {
	State, Refused string
	Difference     []string
	Conflicts      []struct{ Stack, Catalog string }
	NewInputs      []struct{ Name string } `json:"new_inputs"`
}

func (c *ownCatalog) recipe(name string) (out recipeAnswer) {
	c.t.Helper()
	w := request(c.s, http.MethodGet, "/api/stacks/local/"+name+"/recipe", "", bearer)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		c.t.Fatal(w.Code, w.Body)
	}
	return out
}

func (c *ownCatalog) file(name string) string {
	c.t.Helper()
	text, err := c.st.ReadFile(store.StackID(name), "compose.pkl")
	if err != nil {
		c.t.Fatal(err)
	}
	return text
}

func (c *ownCatalog) edit(name, old, next string) {
	c.t.Helper()
	if err := c.st.WriteFile(store.StackID(name), "compose.pkl", strings.Replace(c.file(name), old, next, 1)); err != nil {
		c.t.Fatal(err)
	}
}

var (
	hiddenField = regexp.MustCompile(`type="hidden" name="(seen|shown|recipe)" value="([^"]*)"`)
	fileField   = regexp.MustCompile(`(?s)<textarea[^>]*name="file"[^>]*>\n(.*?)</textarea>`)
)

// form is what the review page would post as it is.
func (c *ownCatalog) form(page string) url.Values {
	v := url.Values{"_csrf": {c.csrf}}
	for _, m := range hiddenField.FindAllStringSubmatch(page, -1) {
		v.Set(m[1], m[2])
	}
	if m := fileField.FindStringSubmatch(page); m != nil {
		v.Set("file", strings.ReplaceAll(html.UnescapeString(m[1]), "\n", "\r\n"))
	}
	return v
}

func TestCatalogNewerRecipe(t *testing.T) {
	t.Parallel()
	c := newOwnCatalog(t)
	c.make("notes")
	offered := func() bool {
		_, page, _ := c.get("/stacks/local/notes")
		return strings.Contains(page, `href="/stacks/local/notes/recipe"`)
	}
	if got := c.recipe("notes"); got.State != "current" || offered() {
		t.Fatal(got)
	}

	c.edit("notes", `PORT")`, `PORT") // mine`)
	c.publish(nextMeta, nextPkl)
	got := c.recipe("notes")
	if got.State != "newer" || got.Refused != "" || len(got.Conflicts) != 0 || len(got.NewInputs) != 2 ||
		!strings.Contains(strings.Join(got.Difference, "\n"), `+image = "notes:2"`) || !offered() {
		t.Fatalf("%+v", got)
	}

	code, page, _ := c.get("/stacks/local/notes/recipe")
	if code != http.StatusOK || !strings.Contains(page, "not from Brine") || !strings.Contains(page, `name="input_title"`) ||
		!strings.Contains(page, `value="My notes"`) || strings.Contains(page, `name="input_port"`) {
		t.Fatal(code, page)
	}
	form := c.form(page)

	// Text other than that whose difference was shown is shown first.
	edited := c.form(page)
	edited.Set("file", edited.Get("file")+"# by hand\r\n")
	edited.Set("input_title", "Mine")
	code, again, _ := c.post("/stacks/local/notes/recipe/accept", edited)
	if code != http.StatusConflict || !strings.Contains(again, "This is the difference with your edits") || strings.Contains(c.file("notes"), "notes:2") {
		t.Fatal(code, again)
	}

	// A refused value changes nothing.
	form.Set("input_title", "")
	if code, body, _ := c.post("/stacks/local/notes/recipe/accept", form); code != http.StatusConflict || !strings.Contains(body, "Title: is required") || strings.Contains(c.file("notes"), "notes:2") {
		t.Fatal(code, body)
	}

	sent := len(c.sent())
	edited = c.form(again)
	edited.Set("input_title", "Mine")
	edited.Set("input_password", typedMarker)
	code, body, header := c.post("/stacks/local/notes/recipe/accept", edited)
	if code != http.StatusSeeOther || header.Get("Location") != "/stacks/local/notes" {
		t.Fatal(code, header, body)
	}
	want := "import \"dill:helpers\" as dill\nname = \"notes\"\nport = dill.required(\"PORT\") // mine\n\nimage = \"notes:2\"\n\nrestart = \"always\"\n\ntitle = dill.required(\"TITLE\")\n# by hand\n"
	if got := c.file("notes"); got != want {
		t.Fatalf("%q", got)
	}
	// Its first version, the edit by hand and the accepted recipe.
	if got := saves(t, c.s, "notes"); len(got) != 3 || got[1] != "outside" || got[2] != "browser local" {
		t.Fatal(got)
	}
	values, err := c.runner.Variables.Values("notes")
	if err != nil || values["PORT"] != "3000" || values["TITLE"] != "Mine" {
		t.Fatal(values, err)
	}
	if now := c.sent(); len(now) != sent+1 || now[sent] != typedMarker {
		t.Fatal("the new secret was not written")
	}
	if kept := auditFile(t, c.s); !strings.Contains(kept, "stack.recipe.accept") || strings.Contains(kept+body, typedMarker) {
		t.Fatal(kept)
	}
	if calls := c.log(t); strings.Contains(calls, "plan") || strings.Contains(calls, "apply") {
		t.Fatal("something was deployed:", calls)
	}
	if got := c.recipe("notes"); got.State != "current" || offered() {
		t.Fatal(got)
	}

	// Where the two meet, the person chooses.
	c.edit("notes", `"notes:2"`, `"notes:2-mine"`)
	c.publish(nextMeta, strings.Replace(nextPkl, "notes:2", "notes:3", 1))
	got = c.recipe("notes")
	if len(got.Conflicts) != 1 || got.Conflicts[0].Catalog != "image = \"notes:3\"\n" || got.Difference != nil || len(got.NewInputs) != 0 {
		t.Fatalf("%+v", got)
	}
	_, page, _ = c.get("/stacks/local/notes/recipe")
	if !strings.Contains(page, "overlap in one place") || strings.Contains(page, ">Accept<") || strings.Contains(page, "&lt;&lt;&lt;") {
		t.Fatal(page)
	}
	choose := c.form(page)
	choose.Set("choice_0", "theirs")
	_, page, _ = c.post("/stacks/local/notes/recipe", choose)
	if form = c.form(page); !strings.Contains(form.Get("file"), `image = "notes:3"`) || !strings.Contains(form.Get("file"), "// mine") {
		t.Fatal(page)
	}
	// A stack changed since the page was drawn is reviewed again.
	c.edit("notes", "# by hand", "# later")
	if code, body, _ := c.post("/stacks/local/notes/recipe/accept", form); code != http.StatusConflict || !strings.Contains(body, "changed since you looked") {
		t.Fatal(code, body)
	}

	// Skipped is not offered until the recipe changes again.
	_, page, _ = c.get("/stacks/local/notes/recipe")
	skip := c.form(page)
	if code, body, _ := c.post("/stacks/local/notes/recipe/skip", skip); code != http.StatusSeeOther {
		t.Fatal(code, body)
	}
	if got := c.recipe("notes"); got.State != "skipped" || offered() {
		t.Fatal(got)
	}
	c.publish(nextMeta, strings.Replace(nextPkl, "notes:2", "notes:4", 1))
	if got := c.recipe("notes"); got.State != "newer" || !offered() {
		t.Fatal(got)
	}

	// Nothing is said of an app that is gone, or of a removed catalog.
	c.publish("", "")
	if got := c.recipe("notes"); got.State != "unavailable" || offered() {
		t.Fatal(got)
	}
	c.publish(nextMeta, nextPkl)
	c.post("/settings/catalogs/"+c.id+"/remove", url.Values{"_csrf": {c.csrf}})
	if got := c.recipe("notes"); got.State != "unavailable" || offered() {
		t.Fatal(got)
	}
}

func TestCatalogNewerRecipeRefused(t *testing.T) {
	t.Parallel()
	c := newOwnCatalog(t)
	for _, name := range []string{"agent", "gone"} {
		c.make(name)
	}
	c.publish(firstMeta, strings.Replace(firstPkl, "notes:1", "notes:2", 1))
	testutil.OK(t, c.st.MarkAgentSource("agent", ""))
	if err := c.st.SetEntrypoint("gone", "missing.pkl"); err != nil {
		// The store keeps the entrypoint among the files, so take it away.
		stack, getErr := c.st.Get("gone")
		if getErr != nil || os.Remove(stack.PklPath) != nil {
			t.Fatal(err, getErr)
		}
	}
	for name, why := range map[string]string{"agent": "An agent wrote", "gone": "is gone", "example": "not made from a catalog app"} {
		got := c.recipe(name)
		_, page, _ := c.get("/stacks/local/" + name + "/recipe")
		if !strings.Contains(got.Refused+page, why) || strings.Contains(page, ">Accept<") {
			t.Errorf("%s: %+v %s", name, got, page)
		}
		if name == "example" && got.State != "none" {
			t.Error(got.State)
		}
	}
}

// A stack from Git is not told of a recipe it could only be refused, and a
// deleted stack leaves no record of its app.
func TestCatalogNewerRecipeGitAndDeleted(t *testing.T) {
	t.Parallel()
	c := newOwnCatalog(t)
	c.make("notes")
	c.publish(firstMeta, strings.Replace(firstPkl, "notes:1", "notes:2", 1))
	kept := filepath.Join(c.s.Config.DataDir, "catalog-stacks", "notes.json")
	repo, err := c.st.RepoDir("notes")
	if err != nil || os.MkdirAll(repo, 0o700) != nil || os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte(c.file("notes")), 0o600) != nil {
		t.Fatal(err)
	}
	testutil.OK(t, c.st.SwitchToGit("notes", &store.GitSource{URL: "https://example.invalid/apps.git", Branch: "main"}, "compose.pkl"))
	_, page, _ := c.get("/stacks/local/notes")
	_, review, _ := c.get("/stacks/local/notes/recipe")
	if strings.Contains(page, "newer recipe for this app") || !strings.Contains(review, "from Git now") || strings.Contains(review, ">Accept<") {
		t.Fatal(page, review)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatal(err)
	}
	if w := request(c.s, http.MethodDelete, "/api/stacks/local/notes", `{"keep_containers":true}`, bearer); w.Code >= 300 {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := os.Stat(kept); !os.IsNotExist(err) {
		t.Fatal("the record stayed:", err)
	}
}

func TestCatalogNewerRecipeDenials(t *testing.T) {
	t.Parallel()
	c := newOwnCatalog(t)
	c.make("notes")
	c.publish(firstMeta, strings.Replace(firstPkl, "notes:1", "notes:2", 1))
	_, page, _ := c.get("/stacks/local/notes/recipe")
	form := c.form(page).Encode()
	// The same server, as other people and a token reach it.
	other := &classFixture{s: c.s, authn: c.s.Auth}
	pages := []string{"/stacks/local/notes/recipe", "/api/stacks/local/notes/recipe"}
	posts := []string{"/stacks/local/notes/recipe", "/stacks/local/notes/recipe/accept", "/stacks/local/notes/recipe/skip"}
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		p := other.session(t, "sso:"+role.String(), role)
		for _, path := range pages {
			if w := other.send(other.as(p, true, http.MethodGet, path)); w.Code != http.StatusForbidden {
				t.Error(role, path, w.Code)
			}
		}
		for _, path := range posts {
			if w := other.send(other.as(p, true, http.MethodPost, path)); w.Code != http.StatusForbidden {
				t.Error(role, path, w.Code)
			}
		}
		if w := other.send(other.as(p, true, http.MethodGet, "/stacks/local/notes")); strings.Contains(w.Body.String(), "newer recipe") {
			t.Error(role, "is told of the recipe")
		}
	}
	owner := other.session(t, "sso:owner", auth.RoleOwner)
	for _, path := range posts {
		if w := request(c.s, http.MethodPost, path, form, nil); w.Code != http.StatusUnauthorized && w.Code != http.StatusSeeOther {
			t.Error("signed out", path, w.Code)
		}
		if w := other.send(other.as(owner, false, http.MethodPost, path)); w.Code != http.StatusForbidden {
			t.Error("no CSRF token", path, w.Code)
		}
		// Accepting and skipping stay in a browser session.
		if path != "/stacks/local/notes/recipe" {
			if w := request(c.s, http.MethodPost, path, form, bearer); w.Code != http.StatusForbidden {
				t.Error("a token", path, w.Code)
			}
		}
	}
	if w := request(c.s, http.MethodGet, "/api/stacks/local/notes/recipe", "", nil); w.Code != http.StatusUnauthorized {
		t.Error("signed out:", w.Code)
	}
	for _, path := range []string{"/stacks/local/nope/recipe", "/api/stacks/local/nope/recipe"} {
		if code, _, _ := c.get(path); code != http.StatusNotFound {
			t.Error(path, code)
		}
	}
	// A form of one stack is not another's.
	c.make("second")
	c.publish(firstMeta, strings.Replace(firstPkl, "notes:1", "notes:3", 1))
	stale, _ := url.ParseQuery(form)
	if code, _, _ := c.post("/stacks/local/second/recipe/accept", stale); code != http.StatusConflict || strings.Contains(c.file("second"), "notes:3") {
		t.Error("another stack's form:", code)
	}
}
