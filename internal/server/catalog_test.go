package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/testutil"
)

// catalogServer is Brine with its own agent taking secret files, and variables.
func catalogServer(t *testing.T) typedFixture {
	t.Helper()
	f := typedServer(t)
	variables, err := configvars.New(f.s.Config.DataDir, f.st)
	if err != nil {
		t.Fatal(err)
	}
	f.runner.Variables = variables
	// The fixture's host takes a write only with this owner and mode.
	f.host.grants = []*agentapi.SecretGrant{{Name: "admin-password", Uid: 7, Gid: 8, Mode: 0o440}, {Name: "db-password", Uid: 7, Gid: 8, Mode: 0o440}}
	f.log(t)
	return f
}

func (f typedFixture) api(body string, headers map[string]string) (int, string) {
	w := request(f.s, http.MethodPost, "/api/catalog/stacks", body, headers)
	return w.Code, w.Body.String()
}

func TestCatalogAPIListsAndMakes(t *testing.T) {
	t.Parallel()
	f := catalogServer(t)
	w := request(f.s, http.MethodGet, "/api/catalog", "", bearer)
	var list struct {
		Apps []struct{ Source, ID, From string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK || len(list.Apps) != 12 || list.Apps[0].Source != "brine" || list.Apps[0].From != "Brine" {
		t.Fatal(w.Code, err, w.Body)
	}

	code, body := f.api(`{"source":"brine","app":"uptime-kuma","name":"kuma","values":{"port":"3999"}}`, bearer)
	if code != http.StatusCreated || !strings.Contains(body, `"secrets_needed":[]`) {
		t.Fatal(code, body)
	}
	recipe, err := f.st.ReadFile("kuma", "compose.pkl")
	if err != nil || !strings.Contains(recipe, `name = "kuma"`) || !strings.HasPrefix(recipe, `amends "`+pkl.SchemaURI+`"`) {
		t.Fatal(recipe, err)
	}
	if held, err := f.st.AgentUnseen("kuma"); err != nil || held {
		t.Error("it is held as an agent's:", err)
	}
	if values, err := f.runner.Variables.Values("kuma"); err != nil || values["PORT"] != "3999" || values["ENGINE"] != "docker" || len(values) != 2 {
		t.Fatal(values, err)
	}
	if calls := f.log(t); calls != "" {
		t.Fatal("the host was asked to do something:", calls)
	}
	if !strings.Contains(auditFile(t, f.s), `"stack.create"`) {
		t.Fatal("not audited")
	}

	// A token types no secret: the stack is made and the answer names them.
	code, body = f.api(`{"source":"brine","app":"miniflux","name":"reader"}`, bearer)
	if code != http.StatusCreated || !strings.Contains(body, `"secrets_needed":["admin-password","db-password"]`) || len(f.sent()) != 0 {
		t.Fatal(code, body, f.sent())
	}

	for name, tc := range map[string]struct {
		body string
		code int
	}{
		"existing stack": {`{"source":"brine","app":"uptime-kuma","name":"kuma"}`, http.StatusBadRequest},
		"a secret":       {`{"source":"brine","app":"miniflux","name":"other","values":{"db-password":"` + typedMarker + `"}}`, http.StatusBadRequest},
		"unknown value":  {`{"source":"brine","app":"uptime-kuma","name":"other","values":{"x":"1"}}`, http.StatusBadRequest},
		"bad value":      {`{"source":"brine","app":"uptime-kuma","name":"other","values":{"port":"0"}}`, http.StatusBadRequest},
		"secret name":    {`{"source":"brine","app":"miniflux","name":"other_1"}`, http.StatusBadRequest},
		"unpaired host":  {`{"source":"brine","app":"uptime-kuma","name":"other","host":"nope"}`, http.StatusBadRequest},
		"unknown app":    {`{"source":"brine","app":"nope","name":"other"}`, http.StatusNotFound},
		"unknown source": {`{"source":"nope","app":"uptime-kuma","name":"other"}`, http.StatusNotFound},
		"unknown key":    {`{"source":"brine","app":"uptime-kuma","name":"other","deploy":true}`, http.StatusBadRequest},
	} {
		if code, body := f.api(tc.body, bearer); code != tc.code || strings.Contains(body, typedMarker) {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if _, err := f.st.Get("other"); err == nil {
		t.Fatal("a refused request made a stack")
	}
	if strings.Contains(auditFile(t, f.s), typedMarker) {
		t.Fatal("a secret is in the audit log")
	}
}

// A host whose agent takes no secret files offers no app that needs one.
func TestCatalogNeedsAHostThatTakesSecrets(t *testing.T) {
	t.Parallel()
	s, st, runner, _ := dispatcherServer(t)
	variables, err := configvars.New(s.Config.DataDir, st)
	if err != nil {
		t.Fatal(err)
	}
	runner.Variables = variables
	w := request(s, http.MethodPost, "/api/catalog/stacks", `{"source":"brine","app":"miniflux","name":"reader"}`, bearer)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cannot take secret files") {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := st.Get("reader"); err == nil {
		t.Fatal("a stack was made")
	}
}

func TestCatalogDenials(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	const body = `{"source":"brine","app":"uptime-kuma","name":"kuma"}`
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		p := f.session(t, "sso:"+role.String(), role)
		for _, r := range []*http.Request{f.as(p, true, http.MethodGet, "/api/catalog"), f.as(p, true, http.MethodPost, "/api/catalog/stacks")} {
			if w := f.send(r); w.Code != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", role, r.Method, r.URL.Path, w.Code)
			}
		}
	}
	if w := request(f.s, http.MethodPost, "/api/catalog/stacks", body, nil); w.Code != http.StatusUnauthorized {
		t.Error("signed out:", w.Code)
	}
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	if w := f.send(f.as(owner, false, http.MethodPost, "/api/catalog/stacks")); w.Code != http.StatusForbidden {
		t.Error("no CSRF token:", w.Code)
	}
}

// A browser's form writes the secrets as typed ones, and keeps none of them.
func TestCatalogFormWritesSecrets(t *testing.T) {
	t.Parallel()
	f := catalogServer(t)
	code, page, _ := f.get("/web/catalog/brine/miniflux")
	if code != http.StatusOK || !strings.Contains(page, `name="input_db-password"`) || !strings.Contains(page, "Brine makes one up") {
		t.Fatal(code, page)
	}
	form := url.Values{"_csrf": {f.csrf}, "plan": {"yes"}, "stack": {"reader"}, "input_port": {"8080"}, "input_admin": {"root"}, "input_admin-password": {typedMarker}}
	code, body, header := f.post("/web/catalog/brine/miniflux", form)
	if code != http.StatusOK || header.Get("HX-Redirect") != "/stacks/reader?plan=1" {
		t.Fatal(code, header, body)
	}
	sent := f.sent()
	if len(sent) != 2 || sent[0] != typedMarker || len(sent[1]) != 43 {
		t.Fatalf("sent %d values", len(sent))
	}
	snapshot, err := f.s.secrets.Store.Load("reader")
	if err != nil || len(snapshot.Bindings) != 2 || !snapshot.Bindings["db-password"].Confirmed {
		t.Fatal(snapshot.Bindings, err)
	}
	if kept := auditFile(t, f.s) + body; strings.Contains(kept, typedMarker) || strings.Contains(kept, sent[1]) {
		t.Fatal("a secret was kept")
	}
	if calls := f.log(t); strings.Contains(calls, "plan") || strings.Contains(calls, "apply") {
		t.Fatal("something was deployed:", calls)
	}

	// A host that refuses the write leaves the stack, and the next page names
	// what it lacks.
	f.host.refuseWrite = true
	form.Set("stack", "second")
	_, _, header = f.post("/web/catalog/brine/miniflux", form)
	if got := header.Get("HX-Redirect"); got != "/stacks/second?secret=admin-password&secret=db-password" {
		t.Fatal(got)
	}

	// A refused form makes nothing and repeats no value.
	form.Set("stack", "third")
	form.Set("input_port", "0")
	_, body, header = f.post("/web/catalog/brine/miniflux", form)
	if header.Get("HX-Redirect") != "" || !strings.Contains(body, "No stack was created") || !strings.Contains(body, `data-entry="input_port"`) || strings.Contains(body, typedMarker) {
		t.Fatal(body)
	}
	if _, err := f.st.Get("third"); err == nil {
		t.Fatal("a stack was made")
	}
}

func (f typedFixture) get(path string) (int, string, http.Header) {
	w := request(f.s, http.MethodGet, path, "", map[string]string{"Cookie": f.cookie})
	return w.Code, w.Body.String(), w.Header()
}

// Another's catalog is added from Git, its texts are shown as text and said to
// be theirs, and removing it keeps the stack.
func TestCatalogFromGit(t *testing.T) {
	t.Parallel()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		testutil.OK(t, os.MkdirAll(filepath.Join(repo, filepath.Dir(name)), 0o700))
		testutil.Write(t, filepath.Join(repo, name), content)
	}
	write("uptime-kuma/app.json", `{"format":1,"name":"Uptime Kuma","about":"<script>alert(1)</script>","inputs":[]}`)
	write("uptime-kuma/compose.pkl", `config { name = "my-app" }`)
	write("broken/app.json", `{"format":9}`)
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "apps"}} {
		if out, err := exec.Command(bin, append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}

	f := catalogServer(t)
	_, body, header := f.post("/settings/catalogs", url.Values{"_csrf": {f.csrf}, "url": {repo}, "branch": {"main"}})
	if header.Get("HX-Redirect") != "/settings/catalogs" {
		t.Fatal(body)
	}
	var list struct {
		Apps []struct{ Source string }
	}
	testutil.OK(t, json.Unmarshal(request(f.s, http.MethodGet, "/api/catalog", "", bearer).Body.Bytes(), &list))
	i := slices.IndexFunc(list.Apps, func(a struct{ Source string }) bool { return a.Source != "brine" })
	if i < 0 {
		t.Fatal("no app of the added catalog", list)
	}
	id := list.Apps[i].Source
	_, page, _ := f.get("/stacks/new")
	if strings.Contains(page, "<script>alert") || !strings.Contains(page, "&lt;script&gt;alert") || strings.Count(page, "Uptime Kuma") != 2 || !strings.Contains(page, `data-form="/web/catalog/`+id+`/uptime-kuma"`) || strings.Count(page, "<small>from ") != 1 || !strings.Contains(page, "format 9") {
		t.Fatal(page)
	}
	if _, page, _ = f.get("/web/catalog/" + id + "/uptime-kuma"); !strings.Contains(page, "not from Brine") {
		t.Fatal(page)
	}
	_, settings, _ := f.get("/settings/catalogs")
	if !strings.Contains(settings, "1 app ") || !strings.Contains(settings, "format 9") {
		t.Fatal(settings)
	}
	_, body, header = f.post("/web/catalog/"+id+"/uptime-kuma", url.Values{"_csrf": {f.csrf}, "stack": {"theirs"}})
	if header.Get("HX-Redirect") != "/stacks/theirs" {
		t.Fatal(body)
	}
	for _, path := range []string{"/refresh", "/remove"} {
		if _, body, header := f.post("/settings/catalogs/"+id+path, url.Values{"_csrf": {f.csrf}}); header.Get("HX-Redirect") == "" {
			t.Fatal(path, body)
		}
	}
	if code, _, _ := f.get("/web/catalog/" + id + "/uptime-kuma"); code != http.StatusNotFound {
		t.Fatal(code)
	}
	if _, err := f.st.ReadFile("theirs", "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"catalog.add"`, `"catalog.refresh"`, `"catalog.remove"`} {
		if !strings.Contains(auditFile(t, f.s), want) {
			t.Error("audit lacks", want)
		}
	}
}

func TestCatalogPageDenials(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	posts := []string{"/web/catalog/brine/uptime-kuma", "/settings/catalogs", "/settings/catalogs/x/refresh", "/settings/catalogs/x/remove"}
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		p := f.session(t, "sso:"+role.String(), role)
		for _, path := range []string{"/stacks/new", "/web/catalog/brine/uptime-kuma", "/web/recipe-stacks/postgres", "/settings/catalogs"} {
			if w := f.send(f.as(p, true, http.MethodGet, path)); w.Code != http.StatusForbidden {
				t.Error(role, path, w.Code)
			}
		}
		for _, path := range posts {
			if w := f.send(f.as(p, true, http.MethodPost, path)); w.Code != http.StatusForbidden {
				t.Error(role, path, w.Code)
			}
		}
	}
	owner := f.session(t, "sso:owner", auth.RoleOwner)
	token := f.token(t, "owner-token", auth.RoleOwner)
	for _, path := range posts {
		if w := request(f.s, http.MethodPost, path, "", nil); w.Code != http.StatusUnauthorized && w.Code != http.StatusSeeOther {
			t.Error("signed out", path, w.Code)
		}
		if w := f.send(f.as(owner, false, http.MethodPost, path)); w.Code != http.StatusForbidden {
			t.Error("no CSRF token", path, w.Code)
		}
		if strings.HasPrefix(path, "/settings") {
			if w := f.send(withToken(token, http.MethodPost, path)); w.Code != http.StatusForbidden {
				t.Error("a token", path, w.Code)
			}
		}
	}
}

// Only who may make a stack is asked what to run.
func TestFirstStartIsTheOwners(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	testutil.OK(t, f.s.Stacks.Delete("web"))
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer, auth.RoleOwner} {
		w := f.send(f.as(f.session(t, "sso:"+role.String(), role), true, http.MethodGet, "/"))
		if asked := strings.Contains(w.Body.String(), "What do you want to run?"); w.Code != http.StatusOK || asked != (role == auth.RoleOwner) {
			t.Error(role, w.Code, "asked:", asked)
		}
	}
}
