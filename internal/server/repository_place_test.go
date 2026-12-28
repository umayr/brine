package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// place is another repository, with web changed, no db, and new.
func (f *changeFixture) place() string {
	f.t.Helper()
	home, other := f.origin, filepath.Join(f.t.TempDir(), "other")
	if out, err := exec.Command("git", "clone", "-q", home, other).CombinedOutput(); err != nil {
		f.t.Fatal(err, string(out))
	}
	f.origin = other
	f.git("rm", "-qr", "db")
	f.git("commit", "-qm", "gone")
	f.commit("web/compose.pkl", changeRecipe+"// elsewhere\n")
	f.commit("new/compose.pkl", changeRecipe)
	f.origin = home
	return other
}

func TestRepositoryPlaceInTheBrowser(t *testing.T) {
	f := newChangeFixture(t)
	other := f.place()
	const review, change = "/web/repositories/homelab/place/review", "/web/repositories/homelab/place"
	f.web(http.MethodGet, "/repositories/homelab", nil, `hx-post="`+review+`"`, `value="`+f.origin+`"`)
	f.web(http.MethodPost, review, url.Values{"folder": {"web"}}, "Goes on as before")
	form := url.Values{"url": {other}, "branch": {"main"}, "folder": {""}, "poll_interval": {"5m"}, "submodules": {"off"}}
	page := f.web(http.MethodPost, review, form, "// elsewhere", "<code>new</code>", ">gone<", "Held until you apply its plan", `name="token"`).Body.String()
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, f.origin)

	f.says(f.web(http.MethodPost, change, form).Body.String(), "ui-alert-wrong")
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, f.origin)
	_, token, _ := strings.Cut(page, `name="token" value="`)
	token, _, _ = strings.Cut(token, `"`)
	form.Set("token", token)
	if w := f.web(http.MethodPost, change, form); w.Header().Get("HX-Refresh") != "true" {
		t.Fatal(w.Body)
	}
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, other)
	f.web(http.MethodGet, "/stacks/local/db", nil, "no longer has this stack")
	f.web(http.MethodGet, "/repositories/homelab", nil, "new")
	f.says(auditFile(t, f.s), "repository.place.set")

	// The interval alone goes without a review, and holds nothing.
	f.web(http.MethodPost, change, url.Values{"poll_interval": {"7m"}})
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, `"poll_interval":"7m"`)
}

func TestRepositoryPlaceByAPI(t *testing.T) {
	f := newChangeFixture(t)
	other := f.place()
	const review, change = "/api/repositories/homelab/place/review", "/api/repositories/homelab/place"
	place := `"url":"` + other + `","poll_interval":"9m"`
	var got struct {
		Token  string
		Commit string
		Stacks []struct {
			Stack string
			Gone  bool
			Held  bool
			Files []struct{ Path, Change string }
		}
		New []struct{ Path string }
	}
	body := f.api(http.MethodPost, review, "{"+place+"}", 200, `"submodule_commits":[]`)
	testutil.OK(t, json.Unmarshal([]byte(body), &got))
	if len(got.Stacks) != 2 || got.Stacks[0].Stack != "db" || !got.Stacks[0].Gone || !got.Stacks[0].Held || got.Stacks[1].Gone || !got.Stacks[1].Held || len(got.Stacks[1].Files) != 1 || got.Stacks[1].Files[0].Path != "compose.pkl" ||
		len(got.New) != 1 || got.New[0].Path != "new" || got.Commit == "" {
		t.Fatalf("%+v", got)
	}
	f.api(http.MethodPost, change, "{"+place+"}", 409)
	f.api(http.MethodPost, change, "{"+place+`,"token":"another"}`, 409)
	f.api(http.MethodPost, change, `{"url":"`+other+`","token":"`+got.Token+`"}`, 409) // another interval
	f.api(http.MethodPost, change, `{"urls":"x"}`, 400, "unknown field")
	f.api(http.MethodPost, review, `{"url":1}`, 400)
	f.api(http.MethodPost, review, `{}`, 400, "nothing would change")
	for _, address := range []string{"https://user:synthetic-secret@example.invalid/x.git", "--upload-pack=synthetic-secret"} {
		if w := f.api(http.MethodPost, review, `{"url":"`+address+`"}`, 400); strings.Contains(w, "synthetic-secret") {
			t.Error("the answer repeats the address:", w)
		}
	}
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, f.origin)

	f.api(http.MethodPost, change, "{"+place+`,"token":"`+got.Token+`"}`, 200, other, `"poll_interval":"9m"`, `"submodules":false`)
	f.api(http.MethodGet, "/api/stacks/local/web/files/compose.pkl", "", 200, "// elsewhere")
	// It cannot be planned from files that are no longer there.
	if w := f.send(withToken(f.ownerToken, http.MethodGet, "/api/stacks/local/db/plan")); w.Code/100 == 2 {
		t.Error("a stack without a recipe was planned:", w.Body)
	}
	if log := auditFile(t, f.s); strings.Contains(log, "synthetic-secret") || !strings.Contains(log, "repository.place.review") {
		t.Error(log)
	}
}

func TestGitDefaults(t *testing.T) {
	f := newChangeFixture(t)
	defaults := url.Values{"poll_interval": {"12m"}, "submodules": {"on"}, "submodule_hosts": {"Modules.example.invalid\nother.example.invalid:8443"}}
	f.web(http.MethodPost, "/settings/git/defaults", defaults, "Saved")
	f.web(http.MethodGet, "/settings/git", nil, `value="12m"`, `name="submodules" checked`, "modules.example.invalid\nother.example.invalid:8443")
	f.web(http.MethodGet, "/repositories", nil, `value="12m"`, `name="submodules" value="on" checked`)
	f.web(http.MethodGet, "/stacks/new?source=git", nil, `value="12m"`, `name="git_submodules" class="ui-switch" checked`)
	// Those that are here keep what they have, and a new one takes them.
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, `"submodules":false`)
	f.api(http.MethodPost, "/api/repositories", `{"url":"`+f.origin+`","folder":"web"}`, 201, `"submodules":true`, `"poll_interval":"12m"`)

	defaults.Set("submodule_hosts", "https://user:synthetic-secret@example.invalid/x")
	if w := f.web(http.MethodPost, "/settings/git/defaults", defaults, "ui-alert-wrong"); strings.Contains(w.Body.String(), "synthetic-secret") {
		t.Error("the answer repeats what was typed:", w.Body)
	}
	if log := auditFile(t, f.s); strings.Contains(log, "synthetic-secret") || !strings.Contains(log, "git.defaults.save") {
		t.Error(log)
	}
}

func TestRepositoryPlaceRoutesRefuse(t *testing.T) {
	f := newChangeFixture(t)
	other := f.place()
	viewer, deployer := f.session(t, "someone", auth.RoleViewer), f.session(t, "deployer", auth.RoleDeployer)
	viewerToken, deployerToken := f.classFixture.token(t, "read", auth.RoleViewer), f.classFixture.token(t, "deploy", auth.RoleDeployer)
	proposeToken := f.proposeToken(t, "agent", "web")
	for _, path := range []string{"/web/repositories/ID/place/review", "/web/repositories/ID/place", "/api/repositories/ID/place/review", "/api/repositories/ID/place"} {
		send := func(r *http.Request) *httptest.ResponseRecorder {
			body := `{"url":"` + other + `"}`
			if strings.HasPrefix(path, "/web/") {
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				body = url.Values{"url": {other}}.Encode()
			}
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			return f.send(r)
		}
		at := strings.Replace(path, "ID", "homelab", 1)
		for who, r := range map[string]*http.Request{
			"signed out":       fixtureRequest(http.MethodPost, at, ""),
			"viewer":           f.as(viewer, true, http.MethodPost, at),
			"deployer":         f.as(deployer, true, http.MethodPost, at),
			"viewer's token":   withToken(viewerToken, http.MethodPost, at),
			"deployer's token": withToken(deployerToken, http.MethodPost, at),
			"an agent's":       withToken(proposeToken, http.MethodPost, at),
			"without its CSRF": f.as(f.owner, false, http.MethodPost, at),
		} {
			if w := send(r); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden && w.Code != http.StatusFound {
				t.Errorf("%s, %s: %d", at, who, w.Code)
			}
		}
		w := send(f.as(f.owner, true, http.MethodPost, strings.Replace(path, "ID", "missing", 1)))
		if failed := w.Code == http.StatusNotFound || strings.Contains(w.Body.String(), "ui-alert-wrong"); !failed {
			t.Errorf("%s of no repository: %d %s", path, w.Code, w.Body)
		}
	}
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, f.origin)
}
