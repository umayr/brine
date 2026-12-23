package server

import (
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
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
    ports: ["80"]
    volumes:
      - ~/sentinel-data:/data
    environment:
      PASSWORD:
`

type composeFixture struct {
	t     *testing.T
	s     *Server
	logs  strings.Builder
	owner map[string]string
}

func newComposeFixture(t *testing.T) *composeFixture {
	s := auditServer(t)
	rs, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The editor lists building blocks, which auditServer has no store for.
	s = New(s.cfg, agent.NewLocalAgent(nil, dill.New()), s.store, rs, nil, s.authn)
	f := &composeFixture{t: t, s: s, owner: map[string]string{"Authorization": "Bearer " + auditToken}}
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
	for k, v := range f.owner {
		headers[k] = v
	}
	w := request(f.s, http.MethodPost, path, form.Encode(), headers)
	return w.Code, w.Body.String()
}

func (f *composeFixture) stacks() int {
	f.t.Helper()
	list, err := f.s.store.List()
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
		`<span class="ui-mono">db</span> · <span class="ui-mono">POSTGRES_PASSWORD</span> (line 17`,
		`<span class="ui-mono">DATABASE_URL</span>`, `>API_TOKEN</span>`, `(has a default)`, `Pins the existing Compose volume shop_dbdata`,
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
		"every problem":     {composeForm(composeRefused, "no"), []string{"5 problems", "<b>Line 3</b> · service <span class=\"ui-mono\">web</span> · <span class=\"ui-mono\">build</span>", "<b>Line 4</b>", "<b>Line 5</b>", "<b>Line 7</b>", "<b>Line 9</b>", "cannot start with ~", "HOST:CONTAINER"}},
		"bad YAML":          {composeForm("services:\n  a: [sentinel\n", "no"), []string{"invalid compose YAML", "<b>Line "}},
		"two documents":     {composeForm("services: {}\n---\nsentinel: 1\n", "no"), []string{"Give one YAML document"}},
		"nothing":           {composeForm("  \n", "no"), []string{"Paste or choose a Compose file."}},
		"no choice":         {with("running", ""), []string{"Say whether the stack is running now."}},
		"stack name":        {with("name", "Not A Name"), []string{"invalid stack name"}},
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
// editor of the new stack then says what is left to do.
func TestComposeCreateSaysWhatIsNext(t *testing.T) {
	f := newComposeFixture(t)
	w := request(f.s, http.MethodPost, "/web/stacks", url.Values{
		"name": {"shop"}, "filename": {"compose.pkl"}, "filecontent": {"config { name = \"shop\" }"},
		"compose_project": {"oldshop"}, "compose_var": {"API_TOKEN", "bad name"},
	}.Encode(), map[string]string{"Authorization": "Bearer " + auditToken, "Content-Type": "application/x-www-form-urlencoded"})
	location := w.Header().Get("HX-Redirect")
	if location != "/stacks/shop/edit?compose=oldshop&var=API_TOKEN" {
		t.Fatalf("redirect %q: %s", location, w.Body)
	}
	body := request(f.s, http.MethodGet, location, "", f.owner).Body.String()
	contains(t, body, "Next: move from Compose", `>oldshop</span>`, "docker compose down -v", `>API_TOKEN</span>`)
	body = request(f.s, http.MethodGet, "/stacks/shop/edit?compose=%3Cb%3E&var=%3Ci%3E", "", f.owner).Body.String()
	if strings.Contains(body, "move from Compose") || strings.Contains(body, "reads these variables") {
		t.Error("a malformed name is shown")
	}
}

// A relative bind is kept for a new stack, and says where; a running stack's is
// written under its Compose folder, which is asked for.
func TestComposeFolders(t *testing.T) {
	f := newComposeFixture(t)
	f.s.web.SetLocalStackData("/var/lib/brine/local-agent/stacks")
	const compose = "services:\n  a:\n    image: a\n    volumes: [\"./data:/data\"]\n"
	_, body := f.post("/web/compose", composeForm(compose, "no"))
	contains(t, body, `source = &#34;./data&#34;`, "/var/lib/brine/local-agent/stacks/shop", "&lt;deploy-dir&gt;/stacks/shop", "Add each file the app reads")
	_, body = f.post("/web/compose", composeForm(compose, "yes"))
	contains(t, body, "Not converted", "needs the folder its Compose file is in")
	form := composeForm(compose, "yes")
	form.Set("folder", "/srv/old-shop")
	_, body = f.post("/web/compose", form)
	contains(t, body, `source = &#34;/srv/old-shop/data&#34;`)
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
