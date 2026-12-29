package server

import (
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/testutil"
)

// A web app with a database, a health check, variables, a bind and a named
// volume. Every value that must not be logged holds "sentinel".
const composeShop = `services:
  web:
    image: ghcr.io/example/shop:${SHOP_VERSION:-1.4}
    ports: ["8080:80"]
    environment:
      DATABASE_URL: postgres://shop:sentinel-url-password@db/shop
      API_TOKEN: ${API_TOKEN}
    labels:
      note: "</textarea><script>sentinel()</script>"
    volumes:
      - /srv/shop/uploads:/uploads
    depends_on:
      db: {condition: service_healthy}
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: sentinel-db-password
    volumes:
      - dbdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD", "pg_isready"]
volumes:
  dbdata:
`

const composeRefused = `services:
  web:
    build: ./sentinel-context
    env_file: .env
    ports: ["80:80/sctp"]
    volumes:
      - ~sentinel-user/data:/data
    environment:
      SINCE: 2026-01-01
`

type composeFixture struct {
	t         *testing.T
	variables *configvars.Store
	s         *Server
	logs      strings.Builder
	owner     map[string]string
}

func newComposeFixture(t *testing.T) *composeFixture {
	s := auditServer(t)
	f := &composeFixture{t: t, variables: s.Agent.Dill().Variables, s: s, owner: map[string]string{"Authorization": "Bearer " + auditToken}}
	previous, previousSlog := log.Writer(), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&f.logs, nil)))
	log.SetOutput(&f.logs)
	t.Cleanup(func() { slog.SetDefault(previousSlog); log.SetOutput(previous) })
	return f
}

// private fails if anything from a Compose file reached a log or the audit log.
func (f *composeFixture) private() {
	f.t.Helper()
	if kept := f.logs.String() + auditFile(f.t, f.s); strings.Contains(kept, "sentinel") || strings.Contains(kept, "1234567") {
		f.t.Errorf("the Compose file reached a log:\n%s", kept)
	}
}

func (f *composeFixture) post(path string, form url.Values) (int, string) {
	headers := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	maps.Copy(headers, f.owner)
	w := request(f.s, http.MethodPost, path, form.Encode(), headers)
	return w.Code, w.Body.String()
}

func (f *composeFixture) stacks() int {
	f.t.Helper()
	list, err := f.s.Stacks.List()
	if err != nil {
		f.t.Fatal(err)
	}
	return len(list)
}

func composeForm(compose, running string) url.Values {
	return url.Values{"name": {"shop"}, "compose": {compose}, "running": {running}}
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("no %q in:\n%s", w, body)
		}
	}
}

func TestComposePageConvertsAndCreatesNothing(t *testing.T) {
	f := newComposeFixture(t)
	code, body := f.post("/web/compose", composeForm(strings.ReplaceAll(composeShop, "\n", "\r\n"), "yes"))
	if code != http.StatusOK {
		t.Fatalf("%d: %s", code, body)
	}
	contains(t, body, `name = &#34;shop&#34;`, `shop_dbdata`, `ownership = &#34;external&#34;`,
		`Secrets in plain text:`, `db · POSTGRES_PASSWORD (line 17)`, `web · DATABASE_URL (line `, `/stacks/secrets/`,
		`>API_TOKEN</span>`, `These variables have a default`, `Pins the existing Compose volume shop_dbdata`,
		`Compose still runs this app`, `aria-controls="compose-notes"`, `notes on the conversion`, `<div id="compose-notes" hidden>`,
		`name="compose_project" value="shop"`, `name="compose_var" value="API_TOKEN"`)
	if strings.Contains(body, "<script>sentinel") {
		t.Error("a value of the file is not escaped")
	}
	// The secrets are listed by key, not by value: the value is only in the recipe.
	notes, _, _ := strings.Cut(body, "<form")
	if strings.Contains(notes, "sentinel") {
		t.Errorf("a value is in the notes:\n%s", notes)
	}

	_, body = f.post("/web/compose", composeForm(composeShop, "no"))
	contains(t, body, "Volumes are new and empty")
	if strings.Contains(body, "compose_project") || strings.Contains(body, "ownership") {
		t.Errorf("a new stack pins volumes:\n%s", body)
	}
	if f.stacks() != 0 {
		t.Error("converting stored a stack")
	}
	f.private()
}

func TestComposePageRefusals(t *testing.T) {
	f := newComposeFixture(t)
	with := func(field, value string) url.Values {
		form := composeForm(composeShop, "yes")
		form.Set(field, value)
		return form
	}
	for name, tc := range map[string]struct {
		form url.Values
		want []string
	}{
		"every problem":     {composeForm(composeRefused, "no"), []string{"4 problems", "<b>Line 3</b> · service <span class=\"ui-mono\">web</span> · <span class=\"ui-mono\">build</span>", `data-env-file=".env"`, "<b>Line 5</b>", "<b>Line 7</b>", "<b>Line 9</b>", "home folder of a named user", "HOST:CONTAINER"}},
		"bad YAML":          {composeForm("services:\n  a: [sentinel\n", "no"), []string{"invalid compose YAML", "<b>Line "}},
		"two documents":     {composeForm("services: {}\n---\nsentinel: 1\n", "no"), []string{"Give one YAML document"}},
		"nothing":           {composeForm("  \n", "no"), []string{"Paste or choose a Compose file."}},
		"no choice":         {with("running", ""), []string{"Say whether the stack is running now."}},
		"stack name":        {with("name", "Not A Name"), []string{"invalid stack name"}},
		"an engine's name":  {with("name", "host"), []string{"a network of their own"}},
		"project name":      {with("project", "Not A Project"), []string{"A Compose project name has lowercase letters"}},
		"port clash":        {composeForm("services:\n  a: {image: a, ports: ['80:80']}\n  b: {image: b, ports: ['80:80']}\n", "no"), []string{"This file cannot be converted."}},
		"over 1 MiB":        {composeForm("#"+strings.Repeat("x", 1<<20), "no"), []string{"larger than 1 MiB"}},
		"over the body cap": {composeForm("#"+strings.Repeat(" ", 4<<20), "no"), []string{"larger than 1 MiB"}},
	} {
		code, body := f.post("/web/compose", tc.form)
		if code != http.StatusOK || strings.Contains(body, "filecontent") || strings.Contains(body, "sentinel-") {
			t.Errorf("%s: %d %.2000s", name, code, body)
		}
		contains(t, body, tc.want...)
	}
	if f.stacks() != 0 {
		t.Error("a refusal stored a stack")
	}
	f.private()
}

func TestComposeAPI(t *testing.T) {
	f := newComposeFixture(t)
	post := func(body map[string]any) (int, string) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		headers := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + auditToken}
		w := request(f.s, http.MethodPost, "/api/compose", string(raw), headers)
		return w.Code, w.Body.String()
	}
	code, body := post(map[string]any{"name": "shop", "compose": composeShop, "running": true, "project": "old-shop"})
	if code != http.StatusOK {
		t.Fatalf("%d: %s", code, body)
	}
	contains(t, body, `"recipe":"amends`, `name = \"shop\"`, `engine = \"docker\"`, `"volumes":["old-shop_dbdata"]`, `"project":"old-shop"`,
		`{"name":"API_TOKEN","required":true}`, `{"service":"db","key":"POSTGRES_PASSWORD","line":17}`)

	code, body = post(map[string]any{"name": "shop", "compose": composeRefused})
	if code != http.StatusUnprocessableEntity || strings.Contains(body, "sentinel-") {
		t.Errorf("refusal: %d %s", code, body)
	}
	contains(t, body, `"line":3,"service":"web","field":"build"`, `"advice":`)
	for name, tc := range map[string]struct {
		body map[string]any
		code int
	}{
		"stack name": {map[string]any{"name": "No", "compose": composeShop}, http.StatusBadRequest},
		"empty":      {map[string]any{"name": "shop"}, http.StatusBadRequest},
		"over 1 MiB": {map[string]any{"name": "shop", "compose": "#" + strings.Repeat("x", 1<<20)}, http.StatusBadRequest},
		"body cap":   {map[string]any{"name": "shop", "compose": strings.Repeat("x", 7<<20)}, http.StatusRequestEntityTooLarge},
	} {
		if code, body := post(tc.body); code != tc.code {
			t.Errorf("%s: %d %.300s", name, code, body)
		}
	}
	if f.stacks() != 0 {
		t.Error("the API stored a stack")
	}
	f.private()
}

// The page's Create button posts the recipe as for a written stack, and the
// page of the new stack then says what is left to do.
func TestComposeCreateSaysWhatIsNext(t *testing.T) {
	f := newComposeFixture(t)
	w := request(f.s, http.MethodPost, "/web/stacks", url.Values{
		"name": {"shop"}, "filename": {"compose.pkl"}, "filecontent": {"name = \"shop\""},
		"compose_project": {"oldshop"}, "compose_var": {"API_TOKEN", "bad name"},
	}.Encode(), map[string]string{"Authorization": "Bearer " + auditToken, "Content-Type": "application/x-www-form-urlencoded"})
	location := w.Header().Get("HX-Redirect")
	if location != "/stacks/local/shop?compose=oldshop&var=API_TOKEN" {
		t.Fatalf("redirect %q: %s", location, w.Body)
	}
	body := request(f.s, http.MethodGet, location, "", f.owner).Body.String()
	contains(t, body, "Next: move from Compose", `>oldshop</span>`, "docker compose down -v", `>API_TOKEN</span>`)
	body = request(f.s, http.MethodGet, "/stacks/local/shop?compose=%3Cb%3E&var=%3Ci%3E", "", f.owner).Body.String()
	if strings.Contains(body, "move from Compose") || strings.Contains(body, "reads these variables") {
		t.Error("a malformed name is shown")
	}
}

// A relative bind is kept for a new stack, and says where; a running stack's is
// written under its Compose folder, which is asked for.
func TestComposeFolders(t *testing.T) {
	f := newComposeFixture(t)
	f.s.web.LocalData = "/var/lib/brine/local-agent/stacks"
	const compose = "services:\n  a:\n    image: a\n    volumes: [\"./data:/data\"]\n"
	_, body := f.post("/web/compose", composeForm(compose, "no"))
	contains(t, body, `bind = &#34;./data&#34;`, "/var/lib/brine/local-agent/stacks/shop", "&lt;deploy-dir&gt;/stacks/shop", "Add each file the app reads")
	_, body = f.post("/web/compose", composeForm(compose, "yes"))
	contains(t, body, "Not converted", "needs the folder its Compose file is in")
	form := composeForm(compose, "yes")
	form.Set("folder", "/srv/old-shop")
	_, body = f.post("/web/compose", form)
	contains(t, body, `bind = &#34;/srv/old-shop/data&#34;`)
	if strings.Contains(body, "local-agent") {
		t.Errorf("an absolute path said to be kept by Brine:\n%s", body)
	}
	headers := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + auditToken}
	for input, want := range map[string]string{
		`"running":false`:                         `"folders":["./data"]`,
		`"running":true,"folder":"/srv/old-shop"`: `/srv/old-shop/data`,
	} {
		raw, _ := json.Marshal(compose)
		w := request(f.s, http.MethodPost, "/api/compose", `{"name":"shop",`+input+`,"compose":`+string(raw)+`}`, headers)
		contains(t, w.Body.String(), want)
	}
}

const composeWithEnv = `services:
  web:
    image: web:${TAG}
    env_file:
      - .env
      - {path: extra.env, required: false}
  worker:
    image: web
    env_file: worker.env
    environment:
      OWN: ${OWN}
`

// Every value of an env file holds "sentinel", which no log, audit record or
// answer may.
var composeEnv = map[string]string{
	".env":       "TAG=1\r\nDB_PASSWORD=sentinel-db\r\nTz=sentinel-zone\r\n",
	"extra.env":  "",
	"worker.env": "DB_PASSWORD=sentinel-worker\n",
}

var composeEnvValues = map[string]string{"TAG": "1", "DB_PASSWORD": "sentinel-db", "TZ": "sentinel-zone", "WORKER_DB_PASSWORD": "sentinel-worker"}

func envForm(files map[string]string) url.Values {
	form := composeForm(composeWithEnv, "no")
	for _, name := range []string{".env", "extra.env", "worker.env"} {
		if text, ok := files[name]; ok {
			form.Add("env_name", name)
			form.Add("env_text", text)
		}
	}
	return form
}

func createForm(files map[string]string) url.Values {
	form := envForm(files)
	form.Set("filename", "compose.pkl")
	form.Set("filecontent", "// edited\n\n")
	form.Add("compose_var", "OWN")
	return form
}

// nothing fails if a stack or a variable of one was stored.
func (f *composeFixture) nothing(when string) {
	f.t.Helper()
	if f.stacks() != 0 {
		f.t.Errorf("%s: a stack was stored", when)
	}
	raw, err := os.ReadFile(filepath.Join(f.s.Config.DataDir, "config-variables", "variables.json"))
	if err == nil && strings.Contains(string(raw), "sentinel") {
		f.t.Errorf("%s: a value was stored: %s", when, raw)
	}
}

func TestComposeEnvFilesPage(t *testing.T) {
	f := newComposeFixture(t)
	code, body := f.post("/web/compose", envForm(nil))
	contains(t, body, `data-env-file=".env"`, `data-env-file="extra.env"`, `data-env-file="worker.env"`, "(may be left empty)", "Paste or choose each one")
	if code != http.StatusOK || strings.Contains(body, "compose.pkl") || strings.Contains(body, "Not converted") {
		t.Fatalf("%d %s", code, body)
	}
	// Only the optional file is new to the page: still no recipe.
	without := maps.Clone(composeEnv)
	delete(without, "extra.env")
	_, body = f.post("/web/compose", envForm(without))
	if strings.Contains(body, "compose.pkl") {
		t.Errorf("a recipe before every file had its box:\n%s", body)
	}
	_, body = f.post("/web/compose", envForm(composeEnv))
	contains(t, body, `hx-post="/web/compose/stacks"`, `values from the env files: DB_PASSWORD, TAG, TZ, WORKER_DB_PASSWORD.`, `name="compose_var" value="OWN"`, `dill.required(&#34;WORKER_DB_PASSWORD&#34;)`)
	if strings.Contains(body, "sentinel") || strings.Contains(body, `name="compose_var" value="TAG"`) {
		t.Errorf("review:\n%s", body)
	}
	f.nothing("convert")

	w := request(f.s, http.MethodPost, "/web/compose/stacks", createForm(composeEnv).Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Authorization": "Bearer " + auditToken})
	if w.Header().Get("HX-Redirect") != "/stacks/local/shop?var=OWN" {
		t.Fatalf("%s %s", w.Header().Get("HX-Redirect"), w.Body)
	}
	if recipe, err := f.s.Stacks.ReadPkl("shop"); err != nil || !strings.Contains(recipe, "// edited") || strings.Contains(recipe, "sentinel") {
		t.Errorf("%q %v", recipe, err)
	}
	if got, err := f.variables.Values("shop"); err != nil || !maps.Equal(got, composeEnvValues) {
		t.Errorf("%v %v", got, err)
	}
	// A second try with the same name changes nothing.
	changed := maps.Clone(composeEnv)
	changed["worker.env"] = "DB_PASSWORD=sentinel-other\n"
	_, body = f.post("/web/compose/stacks", createForm(changed))
	contains(t, body, "Stack not created", "already exists")
	if got, _ := f.variables.Values("shop"); !maps.Equal(got, composeEnvValues) {
		t.Errorf("an existing stack's variables changed: %v", got)
	}
	if strings.Contains(body, "sentinel") {
		t.Error(body)
	}
	f.private()
}

func TestComposeEnvFilesRefusalsStoreNothing(t *testing.T) {
	f := newComposeFixture(t)
	with := func(name, text string) map[string]string {
		files := maps.Clone(composeEnv)
		files[name] = text
		return files
	}
	for what, c := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"a line that would interpolate": {with("worker.env", "A=1\nDB_PASSWORD=sentinel$x\n"), []string{"env file <span class=\"ui-mono\">worker.env</span>", "Line 2"}},
		"a required file left empty":    {with("worker.env", ""), []string{"the contents of worker.env are needed"}},
		"a value too large":             {with("worker.env", "BIG=sentinel"+strings.Repeat("x", 17000)), []string{"The value of BIG is larger"}},
		"too large together":            {with("worker.env", "#sentinel"+strings.Repeat("x", 1<<20)), []string{"larger than 1 MiB together"}},
	} {
		_, body := f.post("/web/compose", envForm(c.files))
		contains(t, body, c.want...)
		if strings.Contains(body, "sentinel") {
			t.Errorf("%s: a value is shown:\n%.2000s", what, body)
		}
		_, body = f.post("/web/compose/stacks", createForm(c.files))
		contains(t, body, "Stack not created")
		if strings.Contains(body, "sentinel") {
			t.Errorf("%s: a value is shown:\n%.2000s", what, body)
		}
		f.nothing(what)
	}
	// Saving the variables fails: there is room for none.
	full := []string{}
	for i := range 509 {
		full = append(full, fmt.Sprintf(`"other-%d":{"created_at":"2026-12-01T00:00:00Z","values":{"NOTE":"%s"}}`, i, strings.Repeat("x", 16384)))
	}
	testutil.Write(t, filepath.Join(f.s.Config.DataDir, "config-variables", "variables.json"), `{"global":{},"stacks":{`+strings.Join(full, ",")+`}}`)
	_, body := f.post("/web/compose/stacks", createForm(with("worker.env", "BIG="+strings.Repeat("sentinel", 2000))))
	contains(t, body, "Stack not created", "all stacks together can take 8 MiB")
	if strings.Contains(body, "sentinel") {
		t.Error("a value is shown")
	}
	f.nothing("a full variable store")
	f.private()
}

func TestComposeEnvFilesAPI(t *testing.T) {
	f := newComposeFixture(t)
	post := func(path string, body map[string]any) (int, string) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := request(f.s, http.MethodPost, path, string(raw), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + auditToken})
		return w.Code, w.Body.String()
	}
	code, body := post("/api/compose", map[string]any{"name": "shop", "compose": composeWithEnv})
	contains(t, body, `"env_files":[{"name":".env","required":true},{"name":"extra.env","required":false},{"name":"worker.env","required":true}]`)
	if code != http.StatusUnprocessableEntity {
		t.Errorf("%d %s", code, body)
	}
	code, body = post("/api/compose", map[string]any{"name": "shop", "compose": composeWithEnv, "env_files": composeEnv})
	if code != http.StatusOK || strings.Contains(body, "sentinel") {
		t.Errorf("%d %s", code, body)
	}
	for what, c := range map[string]struct {
		files map[string]string
		code  int
	}{
		"missing":  {nil, http.StatusUnprocessableEntity},
		"bad line": {map[string]string{".env": "sentinel", "worker.env": "A=1"}, http.StatusUnprocessableEntity},
		"too big":  {map[string]string{".env": "A=sentinel" + strings.Repeat("x", 17000), "worker.env": "A=1"}, http.StatusBadRequest},
	} {
		code, body := post("/api/stacks", map[string]any{"name": "shop", "compose": map[string]any{"compose": composeWithEnv, "env_files": c.files}})
		if code != c.code || strings.Contains(body, "sentinel") {
			t.Errorf("%s: %d %s", what, code, body)
		}
		f.nothing(what)
	}
	code, body = post("/api/stacks", map[string]any{"name": "shop", "compose": map[string]any{"compose": composeWithEnv, "env_files": composeEnv}})
	if code != http.StatusCreated || strings.Contains(body, "sentinel") {
		t.Fatalf("%d %s", code, body)
	}
	if got, err := f.variables.Values("shop"); err != nil || !maps.Equal(got, composeEnvValues) {
		t.Errorf("%v %v", got, err)
	}
	if code, body = post("/api/stacks", map[string]any{"name": "shop", "compose": map[string]any{"compose": composeWithEnv, "env_files": composeEnv}}); code != http.StatusConflict || strings.Contains(body, "sentinel") {
		t.Errorf("%d %s", code, body)
	}
	f.private()
}

// Both routes that save env values need a sign-in, and a browser its CSRF token.
func TestComposeCreateDenied(t *testing.T) {
	f := newComposeFixture(t)
	var cookie string
	login := request(f.s, http.MethodPost, "/login", "user=admin&password=synthetic-password", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	for _, c := range login.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c.Name + "=" + c.Value
		}
	}
	if w := request(f.s, http.MethodGet, "/stacks/new", "", map[string]string{"Cookie": cookie}); cookie == "" || w.Code != http.StatusOK {
		t.Fatalf("not signed in: %d", w.Code)
	}
	api, err := json.Marshal(map[string]any{"name": "shop", "compose": map[string]any{"compose": composeWithEnv, "env_files": composeEnv}})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ path, contentType, body string }{
		{"/web/compose/stacks", "application/x-www-form-urlencoded", createForm(composeEnv).Encode()},
		{"/web/compose", "application/x-www-form-urlencoded", envForm(composeEnv).Encode()},
		{"/api/stacks", "application/json", string(api)},
	} {
		for who, headers := range map[string]map[string]string{
			"nobody":         {},
			"a wrong token":  {"Authorization": "Bearer wrong"},
			"no CSRF token":  {"Cookie": cookie},
			"a wrong token ": {"Cookie": cookie, "X-CSRF-Token": "wrong"},
		} {
			headers["Content-Type"] = route.contentType
			w := request(f.s, http.MethodPost, route.path, route.body, headers)
			if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden && w.Code != http.StatusSeeOther {
				t.Errorf("%s %s: %d %s", route.path, who, w.Code, w.Body)
			}
			if strings.Contains(w.Body.String(), "sentinel") {
				t.Errorf("%s %s: a value is shown", route.path, who)
			}
			f.nothing(route.path + " " + who)
		}
	}
	f.private()
}

// Quadlet files go through the same page and route. A running app's are asked
// for their folder, and what is left to do names the command that stops them.
func TestQuadletPageAndAPI(t *testing.T) {
	f := newComposeFixture(t)
	const files = "# db.container\n[Container]\nImage=postgres:16\nVolume=db.volume:/var/lib/postgresql/data\nEnvironment=POSTGRES_PASSWORD=sentinel-db\n\n# db.volume\n[Volume]\n"
	form := composeForm(strings.ReplaceAll(files, "\n", "\r\n"), "yes")
	// The Compose folder is not the Quadlet files' one.
	form.Set("folder", "/srv/app")
	_, body := f.post("/web/compose", form)
	contains(t, body, "Not converted", "Give the folder these Quadlet files are in")
	form.Set("quadlet_folder", "/etc/containers/systemd")
	_, body = f.post("/web/compose", form)
	contains(t, body, `systemd-db`, "systemd still runs these containers", "These are Podman&#39;s files", "db · POSTGRES_PASSWORD (line 4)",
		`name="quadlet_unit" value="db.service"`, `name="quadlet_file" value="/etc/containers/systemd/db.container"`, "data-create-submit")
	if strings.Contains(body, "compose_project") {
		t.Errorf("a Compose project for Quadlet files:\n%s", body)
	}

	raw, _ := json.Marshal(map[string]any{"name": "shop", "compose": files, "running": true, "folder": "/etc/containers/systemd"})
	w := request(f.s, http.MethodPost, "/api/compose", string(raw), map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + auditToken})
	contains(t, w.Body.String(), `"recipe":"amends`, `systemctl stop db.service`, `daemon-reload`)
	if f.stacks() != 0 {
		t.Error("converting stored a stack")
	}

	w = request(f.s, http.MethodPost, "/web/stacks", url.Values{
		"name": {"shop"}, "filename": {"compose.pkl"}, "filecontent": {"config { name = \"shop\" }"},
		"quadlet_unit": {"db.service"}, "quadlet_file": {"/etc/containers/systemd/db.container"},
	}.Encode(), map[string]string{"Authorization": "Bearer " + auditToken, "Content-Type": "application/x-www-form-urlencoded"})
	location := w.Header().Get("HX-Redirect")
	body = request(f.s, http.MethodGet, location, "", f.owner).Body.String()
	contains(t, body, "Next: move from Quadlet", "systemctl stop db.service", "mv /etc/containers/systemd/db.container")

	// Nobody can put a command of their own on the page.
	for _, query := range []url.Values{
		{"unit": {"db.service;sentinel-cmd"}, "file": {"/etc/containers/systemd/db.container"}},
		{"unit": {"db.service"}, "file": {"/etc/containers/systemd/$(sentinel-cmd).container"}},
		{"unit": {"db.service"}, "file": {"/etc/passwd"}},
		{"unit": {"db.service"}},
	} {
		body = request(f.s, http.MethodGet, "/stacks/local/shop?"+query.Encode(), "", f.owner).Body.String()
		if strings.Contains(body, "move from Quadlet") || strings.Contains(body, "sentinel-cmd") {
			t.Errorf("%v is shown", query)
		}
	}
	f.private()
}
