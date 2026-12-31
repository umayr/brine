package server

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const changeRecipe = "amends \"package://pkg.ushd.ca/dill@0.35.0#/dill.pkl\"\n"

// changeFixture is a server with the workspace stack "own", and the stacks web
// and db of the repository homelab, which is at origin.
type changeFixture struct {
	*classFixture
	t      *testing.T
	origin string
	moved  []string
}

func newChangeFixture(t *testing.T) *changeFixture {
	t.Helper()
	f := &changeFixture{classFixture: newClassFixture(t), t: t, origin: filepath.Join(t.TempDir(), "homelab")}
	testutil.OK(t, os.Mkdir(f.origin, 0o700))
	f.git("init", "-q", "-b", "main")
	f.commit("web/compose.pkl", changeRecipe)
	f.commit("web/part.pkl", "a = 1\n")
	f.commit("db/compose.pkl", changeRecipe)
	cfg := *f.s.Config
	stacks := testutil.Stacks(t, cfg.DataDir)
	testutil.Create(t, stacks, "own", changeRecipe)
	f.s = newServer(t, Deps{Config: &cfg, Stacks: stacks, Auth: f.authn})
	f.s.web.RepositoryMoved = func(name store.StackID) { f.moved = append(f.moved, string(name)) }
	f.api(http.MethodPost, "/api/repositories", `{"url":"`+f.origin+`"}`, 201)
	f.api(http.MethodPost, "/api/repositories/homelab/stacks", `{"stacks":[{"folder":"web","name":"web"},{"folder":"db","name":"db"}]}`, 200)
	return f
}

func (f *changeFixture) git(args ...string) string {
	f.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", f.origin, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// commit makes a commit in the repository, whatever its work tree holds.
func (f *changeFixture) commit(name, content string) {
	f.t.Helper()
	if f.git("for-each-ref") != "" {
		f.git("reset", "-q", "--hard")
	}
	at := filepath.Join(f.origin, name)
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.git("add", "-A")
	f.git("commit", "-qm", "change")
}

func (f *changeFixture) api(method, path, body string, want int, words ...string) string {
	f.t.Helper()
	r := withToken(f.ownerToken, method, path)
	r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	w := f.send(r)
	if w.Code != want {
		f.t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, want, w.Body)
	}
	f.says(w.Body.String(), words...)
	return w.Body.String()
}

// web sends what the owner's browser does.
func (f *changeFixture) web(method, path string, form url.Values, words ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := f.as(f.owner, method != http.MethodGet, method, path)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Body, r.ContentLength = io.NopCloser(strings.NewReader(form.Encode())), int64(len(form.Encode()))
	w := f.send(r)
	if w.Code != 200 {
		f.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	f.says(w.Body.String(), words...)
	return w
}

func (f *changeFixture) says(body string, words ...string) {
	f.t.Helper()
	for _, word := range words {
		if !strings.Contains(body, word) {
			f.t.Fatalf("%q is not in: %s", word, body)
		}
	}
}

func (f *changeFixture) goes(w *httptest.ResponseRecorder, to string) {
	f.t.Helper()
	if got := w.Header().Get("HX-Redirect"); got != to {
		f.t.Fatalf("goes to %q, want %q: %s", got, to, w.Body)
	}
}

func (f *changeFixture) token(stack string) string {
	f.t.Helper()
	var change struct{ Token string }
	if err := json.Unmarshal([]byte(f.api(http.MethodGet, "/api/stacks/local/"+stack+"/change", "", 200)), &change); err != nil || change.Token == "" {
		f.t.Fatal(change, err)
	}
	return change.Token
}

func TestChangeOfARepositorysStackInTheBrowser(t *testing.T) {
	f := newChangeFixture(t)
	const typed = changeRecipe + "// typed\n"
	save := url.Values{"active_file": {"compose.pkl"}, "pkl_content": {typed}, "base": {store.ContentHash([]byte(changeRecipe))}}

	// Off is as it was.
	f.web(http.MethodGet, "/repositories/homelab", nil, "Allow changes from Brine", "needs write access")
	f.web(http.MethodGet, "/stacks/local/web/edit", nil, "Read only")
	f.says(f.web(http.MethodPut, "/web/stacks/local/web", save).Body.String(), "ui-alert-wrong")
	f.web(http.MethodGet, "/stacks/local/web/change", nil, "no pending change")

	f.web(http.MethodPost, "/web/repositories/homelab/changes", url.Values{"allow_changes": {"on"}}, "Saved")
	f.web(http.MethodGet, "/repositories/homelab", nil, `name="allow_changes" aria-describedby="repo-changes-note" checked`)
	f.goes(f.web(http.MethodPut, "/web/stacks/local/web", save), "/stacks/local/web")
	f.web(http.MethodPut, "/web/stacks/local/web", url.Values{"active_file": {"compose.pkl"}, "pkl_content": {"x"}, "base": {"stale"}}, "Not saved: file changed")
	f.goes(f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"more.pkl"}}), "/stacks/local/web/edit?file=more.pkl")
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"part.pkl"}}, "already a file")
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"../db/compose.pkl"}}, "ui-alert-wrong")
	f.goes(f.web(http.MethodDelete, "/web/stacks/local/web/files/part.pkl", nil), "/stacks/local/web/edit")

	// The editor goes on from the change, and everything else from the
	// repository's files.
	edit := f.web(http.MethodGet, "/stacks/local/web/edit", nil, "// typed", "more.pkl", "Review the pending change").Body.String()
	if strings.Contains(edit, "file=part.pkl") || strings.Contains(edit, "Upload a file") {
		t.Error("the editor lists a deleted file or offers an upload")
	}
	page := f.web(http.MethodGet, "/stacks/local/web", nil, "Change not pushed", `href="/stacks/local/web/change"`).Body.String()
	if strings.Contains(page, "// typed") {
		t.Error("the stack's page shows typed text as its source")
	}
	if strings.Contains(f.api(http.MethodGet, "/api/stacks/local/web/files/compose.pkl", "", 200), "typed") {
		t.Error("the stack's source changed")
	}
	if strings.Contains(f.web(http.MethodGet, "/stacks/local/db", nil).Body.String(), "Pending change") {
		t.Error("another stack has the change")
	}

	f.web(http.MethodGet, "/stacks/local/web/change", nil, "web/compose.pkl", "// typed", "new file", "deleted", `value="Update web from Brine"`, f.token("web"))
	// Git refuses a push to the branch a work tree has.
	before := f.git("rev-parse", "main")
	push := url.Values{"token": {f.token("web")}, "message": {"words for the log only"}}
	f.web(http.MethodPost, "/web/stacks/local/web/change/push", push, "refused the push", "Nothing was changed")
	if f.git("rev-parse", "main") != before {
		t.Error("a refused push moved the branch")
	}
	f.git("config", "receive.denyCurrentBranch", "ignore")
	f.goes(f.web(http.MethodPost, "/web/stacks/local/web/change/push", push), "/stacks/local/web")
	if got := f.git("log", "-1", "--format=%s|%P", "main"); got != "words for the log only|"+before {
		t.Errorf("the commit is %q", got)
	}
	if got := f.git("diff-tree", "-r", "--name-status", "--no-commit-id", "main"); got != "M\tweb/compose.pkl\nA\tweb/more.pkl\nD\tweb/part.pkl\n" {
		t.Errorf("the commit has %q", got)
	}
	if strings.Join(f.moved, " ") != "web" {
		t.Errorf("moved: %q", f.moved)
	}
	f.api(http.MethodGet, "/api/stacks/local/web/files/compose.pkl", "", 200, "// typed")
	f.web(http.MethodGet, "/stacks/local/web/change", nil, "no pending change")

	// Only this one's button discards it.
	f.goes(f.web(http.MethodDelete, "/web/stacks/local/web/files/more.pkl", nil), "/stacks/local/web/edit")
	f.goes(f.web(http.MethodPost, "/web/stacks/local/web/change/discard", nil), "/stacks/local/web")
	f.api(http.MethodGet, "/api/stacks/local/web/change", "", 404)

	log := auditFile(t, f.s)
	f.says(log, "repository.changes.set", "stack.change.push", "stack.change.discard")
	if strings.Contains(log, "words for the log") {
		t.Error("the audit log has the commit message")
	}
}

func TestChangeOfARepositorysStackByAPI(t *testing.T) {
	f := newChangeFixture(t)
	const file, change = "/api/stacks/local/web/change/files/compose.pkl", "/api/stacks/local/web/change"
	body := func(text string) string {
		b, _ := json.Marshal(map[string]string{"content": changeRecipe + text})
		return string(b)
	}
	f.api(http.MethodPut, file, body("// one\n"), 403, "not allowed")
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, `"allow_changes":false`)
	// A token does not turn it on.
	f.api(http.MethodPut, "/api/repositories/homelab/changes", `{"allow_changes":true}`, 403, "browser session")
	f.web(http.MethodPost, "/web/repositories/homelab/changes", url.Values{"allow_changes": {"on"}}, "Saved")
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, `"allow_changes":true`)

	f.api(http.MethodPut, file, body("// one\n"), 204)
	f.api(http.MethodPut, file, `{"contents":"x"}`, 400, "unknown field")
	f.api(http.MethodPut, file, `{}`, 400, "ontent")
	f.api(http.MethodDelete, file, "", 400, "entrypoint")
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/.env", body(""), 400)
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/certs%2Fserver.pem", body(""), 400, "keys or passwords")
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/..%2Fdb%2Fcompose.pkl", body(""), 400)
	stale := withToken(f.ownerToken, http.MethodPut, file)
	stale.Header.Set("If-Match", store.ContentHash([]byte(changeRecipe)))
	stale.Body, stale.ContentLength = io.NopCloser(strings.NewReader(body("// two\n"))), int64(len(body("// two\n")))
	if w := f.send(stale); w.Code != http.StatusPreconditionFailed {
		t.Error("a stale save:", w.Code, w.Body)
	}
	f.api(http.MethodGet, change, "", 200, `"state":"pending"`, `"+// one"`, `"change":"changed"`)
	f.api(http.MethodPost, change+"/push", `{"token":"another"}`, 409)

	// A commit of another file does not matter; one of the same file does.
	token := f.token("web")
	f.commit("db/compose.pkl", changeRecipe+"// theirs\n")
	if f.token("web") != token {
		t.Error("a commit of another stack asks for another review")
	}
	f.commit("web/compose.pkl", changeRecipe+"// theirs\n")
	head := f.git("rev-parse", "main")
	f.git("config", "receive.denyCurrentBranch", "ignore")
	f.api(http.MethodPost, change+"/push", `{"token":"`+token+`"}`, 409, "also changed in the repository")
	f.api(http.MethodGet, change, "", 200, `"state":"conflict"`, `"conflict":true`, `"-// theirs"`)
	f.web(http.MethodGet, "/stacks/local/web/change", nil, "The repository changed the same files", "Keep mine")
	if f.git("rev-parse", "main") != head {
		t.Error("a conflict moved the branch")
	}
	f.api(http.MethodPost, change+"/keep", `{"token":"`+token+`"}`, 409)
	f.api(http.MethodPost, change+"/keep", `{"token":"`+f.token("web")+`"}`, 204)
	f.api(http.MethodPost, change+"/push", `{"token":"`+f.token("web")+`"}`, 204)
	if got := f.git("log", "-1", "--format=%s", "main"); got != "Update web from Brine\n" {
		t.Errorf("the message is %q", got)
	}
	f.api(http.MethodGet, "/api/stacks/local/web/files/compose.pkl", "", 200, "// one")

	f.api(http.MethodPut, file, body("// off\n"), 204)
	f.web(http.MethodPost, "/web/repositories/homelab/changes", nil, "Saved")
	f.api(http.MethodPost, change+"/push", `{"token":"x"}`, 403)
	f.web(http.MethodGet, "/stacks/local/web/change", nil, "not allowed", "Discard")
	f.api(http.MethodDelete, change, "", 204)
}

func TestChangeRoutesRefuse(t *testing.T) {
	f := newChangeFixture(t)
	f.web(http.MethodPost, "/web/repositories/homelab/changes", url.Values{"allow_changes": {"on"}}, "Saved")
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/compose.pkl", `{"content":"kept = 1"}`, 204)
	head := f.git("rev-parse", "main")
	f.git("config", "receive.denyCurrentBranch", "ignore")
	token := `{"token":"` + f.token("web") + `"}`
	viewer, deployer := f.session(t, "someone", auth.RoleViewer), f.session(t, "deployer", auth.RoleDeployer)
	viewerToken := f.classFixture.token(t, "read", auth.RoleViewer)
	proposeToken := f.proposeToken(t, "agent", "web")

	for _, route := range []struct{ method, path, body string }{
		{http.MethodPost, "/web/repositories/homelab/changes", ""},
		{http.MethodPut, "/api/repositories/homelab/changes", `{"allow_changes":false}`},
		{http.MethodGet, "/stacks/local/NAME/change", ""},
		{http.MethodPost, "/web/stacks/local/NAME/change/push", ""},
		{http.MethodPost, "/web/stacks/local/NAME/change/keep", ""},
		{http.MethodPost, "/web/stacks/local/NAME/change/discard", ""},
		{http.MethodGet, "/api/stacks/local/NAME/change", ""},
		{http.MethodDelete, "/api/stacks/local/NAME/change", ""},
		{http.MethodPost, "/api/stacks/local/NAME/change/push", token},
		{http.MethodPost, "/api/stacks/local/NAME/change/keep", token},
		{http.MethodPut, "/api/stacks/local/NAME/change/files/compose.pkl", `{"content":"x = 1"}`},
		{http.MethodDelete, "/api/stacks/local/NAME/change/files/part.pkl", ""},
		{http.MethodPut, "/api/stacks/local/NAME/change/files/rules%2Fdisk.yml", `{"content":"x: 1"}`},
		{http.MethodPut, "/web/stacks/local/NAME/files/rules%2Fdisk.yml", ""},
		{http.MethodDelete, "/web/stacks/local/NAME/files/rules%2Fdisk.yml", ""},
	} {
		send := func(r *http.Request) *httptest.ResponseRecorder {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(route.body)), int64(len(route.body))
			return f.send(r)
		}
		path := strings.Replace(route.path, "NAME", "web", 1)
		refused := map[string]*http.Request{
			"signed out":       fixtureRequest(route.method, path, ""),
			"viewer":           f.as(viewer, true, route.method, path),
			"deployer":         f.as(deployer, true, route.method, path),
			"viewer's token":   withToken(viewerToken, route.method, path),
			"an agent's":       withToken(proposeToken, route.method, path),
			"without its CSRF": f.as(f.owner, false, route.method, path),
		}
		if route.method == http.MethodGet {
			delete(refused, "without its CSRF")
		}
		for who, r := range refused {
			if w := send(r); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden && w.Code != http.StatusFound {
				t.Errorf("%s %s, %s: %d", route.method, path, who, w.Code)
			}
		}
		if !strings.Contains(route.path, "NAME") || !strings.Contains(route.path, "/change") {
			continue
		}
		// Stacks without such a change: a workspace stack, and none.
		for _, name := range []string{"own", "missing"} {
			w := send(f.as(f.owner, true, route.method, strings.Replace(route.path, "NAME", name, 1)))
			failed := w.Code == http.StatusNotFound || w.Code == http.StatusBadRequest
			if strings.HasPrefix(route.path, "/web/") {
				failed = strings.Contains(w.Body.String(), "ui-alert-wrong") && w.Header().Get("HX-Redirect") == ""
			}
			if !failed {
				t.Errorf("%s of %s: %d %s", route.path, name, w.Code, w.Body)
			}
		}
	}
	f.api(http.MethodGet, "/api/stacks/local/web/change", "", 200, "+kept = 1")
	f.api(http.MethodGet, "/api/repositories/homelab", "", 200, `"allow_changes":true`)
	if f.git("rev-parse", "main") != head {
		t.Error("something was pushed")
	}
}

// A change is to the stack that was locked, also when its address says something
// else by the time the lock is had.
func TestAChangeIsToTheStackThatWasLocked(t *testing.T) {
	f := newChangeFixture(t)
	f.web(http.MethodPost, "/web/repositories/homelab/changes", url.Values{"allow_changes": {"on"}}, "Saved")
	unlock, err := f.s.Agent.Dill().LockStackContext(t.Context(), "web")
	testutil.OK(t, err)
	body, _ := json.Marshal(map[string]string{"content": changeRecipe + "// waited\n"})
	r := withToken(f.ownerToken, http.MethodPut, "/api/stacks/local/web/change/files/compose.pkl")
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- f.send(r) }()
	waiting := func() bool {
		all := make([]byte, 1<<22)
		for _, one := range strings.Split(string(all[:runtime.Stack(all, true)]), "\n\n") {
			if strings.Contains(one, "LockStackContext") && strings.Contains(one, ".editChange(") {
				return true
			}
		}
		return false
	}
	for !waiting() {
		select {
		case w := <-answer:
			t.Fatal("answered without the lock:", w.Code, w.Body)
		default:
			runtime.Gosched()
		}
	}
	testutil.OK(t, f.s.Stacks.SetHost("web", "h1"))
	unlock()
	if w := <-answer; w.Code != http.StatusNoContent {
		t.Fatal(w.Code, w.Body)
	}
}

func TestPlainFilesOfARepositorysStack(t *testing.T) {
	f := newChangeFixture(t)
	f.commit("web/prometheus.yml", "scrape: 1\n")
	f.commit("web/certs/server.pem", "made-up\n")
	f.api(http.MethodPost, "/api/repositories/homelab/sync", "", 200)
	web := func() *store.Stack {
		st, err := f.s.Stacks.Get("web")
		testutil.OK(t, err)
		return st
	}
	// What a container wrote beside them is none of the stack's files.
	repo, err := f.s.Stacks.RepoDir("web")
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(filepath.Join(repo, "web", "data.db"), []byte("rows"), 0o600))

	// Read only shows them too.
	f.web(http.MethodGet, "/stacks/local/web/edit", nil, "file=prometheus.yml", "Read only")
	f.web(http.MethodGet, "/stacks/local/web", nil, `data-file="prometheus.yml"`, "scrape: 1")
	list := f.api(http.MethodGet, "/api/stacks/local/web/files", "", 200, `"prometheus.yml"`)
	if strings.Contains(list, "data.db") || strings.Contains(list, "server.pem") {
		t.Error("listed:", list)
	}

	f.web(http.MethodPost, "/web/repositories/homelab/changes", url.Values{"allow_changes": {"on"}}, "Saved")
	f.goes(f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"rules/disk.yml"}}), "/stacks/local/web/edit?file=rules%2Fdisk.yml")
	f.web(http.MethodGet, "/stacks/local/web/edit?file=rules%2Fdisk.yml", nil, `id="pkl-editor"`, "Delete file")
	f.web(http.MethodGet, "/stacks/local/web", nil, `data-file="rules/disk.yml"`)
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"data.db"}}, "not in the repository")
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"prometheus.yml/x"}}, "not a folder")
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"rules"}}, "cannot be beside")
	f.web(http.MethodPost, "/web/stacks/local/web/files", url.Values{"filename": {"api.key"}}, "keys or passwords")
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/rules%2Fdisk.yml", `{"content":"disk: 90\n"}`, 204)
	f.api(http.MethodPut, "/api/stacks/local/web/change/files/prometheus.yml", `{"content":"scrape: 2\n"}`, 204)

	// What is typed is the owner's.
	for name, role := range map[string]auth.Role{"viewer": auth.RoleViewer, "deployer": auth.RoleDeployer} {
		who := f.session(t, "plain-"+name, role)
		if w := f.send(f.as(who, false, http.MethodGet, "/stacks/local/web")); w.Code != 200 || strings.Contains(w.Body.String(), "disk: 90") || strings.Contains(w.Body.String(), "rules/disk.yml") {
			t.Error(name, "is shown the pending file:", w.Code)
		}
		if w := f.send(f.as(who, false, http.MethodGet, "/stacks/local/web/edit?file=prometheus.yml")); w.Code != http.StatusForbidden {
			t.Error(name, "has the editor:", w.Code)
		}
	}
	for _, token := range []string{f.classFixture.token(t, "plain-read", auth.RoleViewer), f.proposeToken(t, "plain-agent", "web")} {
		r := withToken(token, http.MethodPut, "/api/stacks/local/web/files/prometheus.yml")
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(`{"content":"x"}`)), 15
		if w := f.send(r); w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized {
			t.Error("a limited token wrote a file:", w.Code)
		}
	}

	f.git("config", "receive.denyCurrentBranch", "ignore")
	f.goes(f.web(http.MethodPost, "/web/stacks/local/web/change/push", url.Values{"token": {f.token("web")}}), "/stacks/local/web")
	if got := f.git("diff-tree", "-r", "--name-status", "--no-commit-id", "main"); got != "M\tweb/prometheus.yml\nA\tweb/rules/disk.yml\n" {
		t.Errorf("the commit has %q", got)
	}
	// What a deploy now ships is what was pushed, and not what a container wrote.
	source, err := f.s.web.Deploys.Source(t.Context(), web(), nil)
	testutil.OK(t, err)
	archive, err := source.Archive()
	testutil.OK(t, err)
	defer archive.Close()
	shipped := map[string]string{}
	for r := tar.NewReader(archive); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		testutil.OK(t, err)
		data, err := io.ReadAll(r)
		testutil.OK(t, err)
		shipped[h.Name] = string(data)
	}
	if shipped["prometheus.yml"] != "scrape: 2\n" || shipped["rules/disk.yml"] != "disk: 90\n" {
		t.Errorf("shipped: %q", shipped)
	}
	if _, ok := shipped["data.db"]; ok {
		t.Error("the data is shipped")
	}
}
