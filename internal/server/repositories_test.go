package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

func TestRepositoryFromConnectToPull(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	origin := filepath.Join(t.TempDir(), "homelab")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(name, content string) {
		t.Helper()
		testutil.OK(t, os.MkdirAll(filepath.Dir(filepath.Join(origin, name)), 0o700))
		testutil.Write(t, filepath.Join(origin, name), content)
		run("add", "-A")
		run("commit", "-qm", "change")
	}
	const recipe = "amends \"package://pkg.ushd.ca/dill@0.35.0#/dill.pkl\"\n"
	testutil.OK(t, os.Mkdir(origin, 0o700))
	run("init", "-q", "-b", "main")
	commit("web/compose.pkl", recipe)
	commit("db/compose.pkl", recipe)

	cfg := *f.s.Config
	stacks := testutil.Stacks(t, cfg.DataDir)
	testutil.Create(t, stacks, "db", recipe+"// workspace\n")
	f.s = newServer(t, Deps{Config: &cfg, Stacks: stacks, Auth: f.authn})

	// Not f.send, whose requests end after two seconds: git takes longer than
	// that on a busy machine, and what it was cut off in is not reported.
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		return w
	}
	call := func(method, path, body string, want int) string {
		t.Helper()
		r := withToken(f.ownerToken, method, path)
		if body != "" {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		}
		w := serve(r)
		if w.Code != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	says := func(body string, words ...string) {
		t.Helper()
		for _, word := range words {
			if !strings.Contains(body, word) {
				t.Fatalf("%q is not in: %s", word, body)
			}
		}
	}

	// The older create names what is wrong.
	for body, want := range map[string]string{
		`{"name":"a","git":{"url":"x","brnch":"main"}}`:             `git.brnch: unknown field`,
		`{"name":"a","gti":{}}`:                                     `gti: unknown field`,
		`{"name":"a","git":{"url":1}}`:                              `git.url: must be a string`,
		`{"git":{"url":"x"}}`:                                       `name: is required`,
		`{"name":"a"}`:                                              `git.url: is required`,
		`{"name":"db","git":{"url":"x"}}`:                           `name: a stack of that name already exists`,
		`{"name":"a","git":{"url":"x","repository":"homelab"}}`:     `git.repository: unknown field`,
		`{"name":"a","git":{"url":"` + origin + `","folder":"no"}}`: `entrypoint: `,
	} {
		status := http.StatusBadRequest
		if want == `entrypoint: ` {
			status = http.StatusBadGateway
		}
		says(call(http.MethodPost, "/api/stacks/git", body, status), want)
	}

	says(call(http.MethodPost, "/api/repositories", `{"url":"`+origin+`","nope":1}`, 400), "nope: unknown field")
	says(call(http.MethodPost, "/api/repositories", `{"url":"`+origin+`"}`, 201), `"id":"homelab"`, `"state":"not added"`)
	says(call(http.MethodGet, "/api/repositories", "", 200), `"branch":"main"`)
	call(http.MethodGet, "/api/repositories/nothing", "", 404)
	call(http.MethodPost, "/api/repositories/nothing/sync", "", 404)
	call(http.MethodPost, "/api/repositories/nothing/stacks", `{"stacks":[{"folder":"web","name":"web"}]}`, 404)

	says(call(http.MethodPost, "/api/repositories/homelab/stacks", `{"stacks":[{"folder":"web","name":"web","host":"unpaired"},{"folder":"web","name":"db"}]}`, 200),
		"that host is not paired", "a stack of that name already exists")
	says(call(http.MethodPost, "/api/repositories/homelab/stacks", `{"stacks":[{"folder":"web","name":"web"}]}`, 200), `"name":"web"}]`)
	if held, err := stacks.AgentUnseen("web"); err != nil || held {
		t.Error("it is held as an agent's:", err)
	}

	// Only a workspace stack is switched, and only to what was shown.
	for _, stack := range []string{"web", "missing", "..%2Fdb"} {
		says(call(http.MethodGet, "/api/repositories/homelab/switch?folder=db&stack="+stack, "", 400), "stack: ")
		says(call(http.MethodPost, "/api/repositories/homelab/switch", `{"stack":"`+stack+`","folder":"db","token":"x"}`, 400), "stack: ")
	}
	call(http.MethodPost, "/api/repositories/homelab/switch", `{"stack":"local/db","folder":"db","token":"stale"}`, 409)
	var compared struct {
		Token string `json:"token"`
	}
	body := call(http.MethodGet, "/api/repositories/homelab/switch?stack=local%2Fdb&folder=db", "", 200)
	says(body, `-// workspace`)
	testutil.OK(t, json.Unmarshal([]byte(body), &compared))

	// The pages, as the owner's browser.
	page := func(path string) string {
		t.Helper()
		w := serve(f.as(f.owner, false, http.MethodGet, path))
		if w.Code != 200 {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := f.as(f.owner, true, http.MethodPost, path)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(form.Encode())), int64(len(form.Encode()))
		return serve(r)
	}
	says(page("/repositories"), `href="/repositories/homelab"`)
	says(page("/repositories/homelab"), `href="/stacks/local/web"`, `name="name_0"`, "Switch a workspace stack")
	says(post("/web/repositories/homelab/switch", url.Values{"stack": {"local/db"}, "folder": {"db"}}).Body.String(), "Switch to the repository", compared.Token)
	says(post("/web/repositories/homelab/stacks", url.Values{}).Body.String(), "Tick the folders")
	says(post("/web/repositories/homelab/remove", nil).Body.String(), "stacks use this repository")
	if w := post("/web/repositories/homelab/switch/apply", url.Values{"stack": {"local/db"}, "folder": {"db"}, "token": {compared.Token}}); w.Header().Get("HX-Redirect") != "/stacks/local/db" {
		t.Fatal(w.Code, w.Body)
	}
	call(http.MethodDelete, "/api/repositories/homelab", "", 409)

	// A person's pull fetches the repository first.
	commit("web/compose.pkl", recipe+"// pulled\n")
	call(http.MethodPost, "/api/stacks/local/web/git/pull", "", 200)
	says(call(http.MethodGet, "/api/stacks/local/web/files/compose.pkl", "", 200), "// pulled")
	commit("db/compose.pkl", recipe+"// synced\n")
	says(call(http.MethodPost, "/api/repositories/homelab/sync", "", 200), `"moved":["local/db"]`)
	call(http.MethodPatch, "/api/stacks/local/web/git", `{"branch":"other"}`, 409)
	call(http.MethodPatch, "/api/stacks/local/web/git", `{"auto_deploy":true}`, 200)

	log := auditFile(t, f.s)
	says(log, "repository.connect", "repository.stacks.add", "repository.stack.switch", "repository.sync", "repository.remove")
}
