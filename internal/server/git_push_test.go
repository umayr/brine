//go:build linux || darwin

package server

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const receivePackType = "application/x-git-receive-pack-request"

// pushFixture is a Brine with a stack whose recipe Dill evaluates, and a host
// that plans it.
type pushFixture struct {
	*cloneFixture
	id    store.StackID
	host  *hosttest.DeployHost
	clone string // of the stack, made with the API token

	mu   sync.Mutex
	hook func(http.ResponseWriter, *http.Request) bool // true when it has answered
}

func newPushFixture(t *testing.T) *pushFixture {
	t.Helper()
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f := &pushFixture{cloneFixture: newCloneFixture(t), id: "app", host: &hosttest.DeployHost{}}
	f.s = remake(t, f.s, func(d *Deps) { d.Hosts.Local = f.host })
	f.s.Agent.Dill().InProcess = &host.ValidateOptions{PklPath: pkl}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		hook := f.hook
		f.mu.Unlock()
		if hook == nil || !strings.HasSuffix(r.URL.Path, "/git-receive-pack") || !hook(w, r) {
			f.s.router.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.url = server.URL

	files := map[string]string{"compose.pkl": "// first\n", "schema.pkl": proposeSchema}
	if _, err := f.s.Stacks.CreateFiles("", "app", "compose.pkl", files); err != nil {
		t.Fatal(err)
	}
	files["notes.conf"] = "one\n" // only a .pkl file is made with a stack
	if err := f.s.Stacks.ReplaceFiles("app", "compose.pkl", files); err != nil {
		t.Fatal(err)
	}
	f.save("local/app", recipe("nginx:1"))
	f.clone = f.cloned(f.ownerToken)
	return f
}

func recipe(image string) string { return proposeRecipe(strconv.Quote(image)) }

func (f *pushFixture) on(hook func(http.ResponseWriter, *http.Request) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hook = hook
}

func (f *pushFixture) cloned(token string) string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), "app")
	f.gitOK(filepath.Dir(dir), token, "clone", f.url+"/git/local/app.git", dir)
	return dir
}

func (f *pushFixture) write(dir, name, content string) {
	f.t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *pushFixture) run(dir string, args ...string) {
	f.t.Helper()
	f.gitOK(dir, "", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
}

func (f *pushFixture) commit(dir, message string) {
	f.t.Helper()
	f.run(dir, "add", "--all", "--force")
	f.run(dir, "commit", "--quiet", "--allow-empty", "-m", message)
}

func (f *pushFixture) files() map[string]string {
	f.t.Helper()
	files, err := f.s.Stacks.Source(f.id)
	if err != nil {
		f.t.Fatal(err)
	}
	return files
}

func (f *pushFixture) repository() string {
	f.t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.s.Config.DataDir, "history", "app-*", "1"))
	if err != nil || len(dirs) != 1 {
		f.t.Fatal(dirs, err)
	}
	return dirs[0]
}

// state is what a refused push leaves as it was: the files, main and the
// versions.
func (f *pushFixture) state() string {
	f.t.Helper()
	dir := f.repository()
	return fmt.Sprintf("%q\n%s%s", f.files(), read(f.t, filepath.Join(dir, "refs/heads/main")), read(f.t, filepath.Join(dir, "versions")))
}

func (f *pushFixture) versions() int {
	f.t.Helper()
	return strings.Count(read(f.t, filepath.Join(f.repository(), "versions")), "\n")
}

// refused pushes and wants each of the words in the terminal and nothing
// changed.
func (f *pushFixture) refused(dir string, args []string, words ...string) {
	f.t.Helper()
	before := f.state()
	out, err := f.git(dir, f.ownerToken, append([]string{"push"}, args...)...)
	if err == nil {
		f.t.Fatalf("pushed: %s", out)
	}
	for _, word := range append(words, "Nothing was changed.") {
		if !strings.Contains(out, word) {
			f.t.Errorf("%q is not said: %s", word, out)
		}
	}
	if after := f.state(); after != before {
		f.t.Errorf("changed:\n%s\nto\n%s", before, after)
	}
}

// fresh makes the clone what the stack is again.
func (f *pushFixture) fresh() {
	f.t.Helper()
	f.gitOK(f.clone, f.ownerToken, "fetch", "--quiet")
	f.run(f.clone, "reset", "--quiet", "--hard", "origin/main")
	f.run(f.clone, "clean", "--quiet", "-fdx")
}

func (f *pushFixture) page(path string) string {
	f.t.Helper()
	r := fixtureRequest(http.MethodGet, path, "")
	r.AddCookie(f.owner.cookie)
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		f.t.Fatal(path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestPushWithGit(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"0", "2"} {
		t.Run("protocol "+protocol, func(t *testing.T) {
			t.Parallel()
			f := newPushFixture(t)
			version := "protocol.version=" + protocol
			push := func() string {
				t.Helper()
				return f.gitOK(f.clone, f.ownerToken, "-c", version, "push")
			}
			entries, versions := f.recorded("stack.update"), f.versions()

			f.write(f.clone, "compose.pkl", recipe("nginx:2"))
			f.commit(f.clone, "Use another image")
			f.write(f.clone, "conf/site.conf", "listen 80\n")
			f.commit(f.clone, "Say where to listen")
			push()
			files := f.files()
			if files["compose.pkl"] != recipe("nginx:2") || files["conf/site.conf"] != "listen 80\n" || files["notes.conf"] != "one\n" {
				t.Fatalf("saved %q", files)
			}
			if got := f.versions(); got != versions+1 {
				t.Fatalf("%d versions, want %d", got, versions+1)
			}
			if got := f.recorded("stack.update"); got != entries+1 {
				t.Fatalf("%d entries, want %d\n%s", got, entries+1, auditFile(t, f.s))
			}
			if len(f.host.PlanReqs) != 0 || f.host.Applies != 0 {
				t.Fatal("the push planned or deployed")
			}
			history := f.page("/web/stacks/local/app/host/history")
			for _, want := range []string{"Pushed", "data-version-subject>Say where to listen<"} {
				if !strings.Contains(history, want) {
					t.Errorf("History does not show %q: %s", want, history)
				}
			}
			if page := f.page("/stacks/local/app"); !strings.Contains(page, "nginx:2") {
				t.Error("the page of the stack does not show the pushed recipe")
			}

			if out := push(); !strings.Contains(out, "Everything up-to-date") {
				t.Errorf("nothing new: %s", out)
			}
			// Commits that change no file are no version, and do not stand in the
			// way of the next push.
			f.commit(f.clone, "Only a note")
			push()
			if got := f.versions(); got != versions+2 {
				t.Fatalf("%d lines", got) // the same version, at the new commit
			}
			if other := f.cloned(f.ownerToken); read(t, filepath.Join(other, "conf/site.conf")) != "listen 80\n" {
				t.Fatal("a clone after does not have the files")
			}
			f.write(f.clone, "notes.conf", "two\n")
			f.commit(f.clone, "A note")
			push()
			if f.files()["notes.conf"] != "two\n" {
				t.Fatal("the push after commits without changes was not saved")
			}

			// A save in the browser since makes the push behind.
			f.save("local/app", recipe("nginx:3"))
			f.write(f.clone, "notes.conf", "three\n")
			f.commit(f.clone, "Another note")
			before := f.state()
			if out, err := f.git(f.clone, f.ownerToken, "-c", version, "push"); err == nil || !strings.Contains(out, "rejected") {
				t.Fatalf("a push that is behind: %v %s", err, out)
			}
			if f.state() != before {
				t.Fatal("changed")
			}
			f.run(f.clone, "-c", "credential.helper=", "config", "pull.rebase", "true")
			f.gitOK(f.clone, f.ownerToken, "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "pull", "--rebase")
			push()
			files = f.files()
			if files["notes.conf"] != "three\n" || files["compose.pkl"] != recipe("nginx:3") {
				t.Fatalf("after pull --rebase: %q", files)
			}
			if all := auditFile(t, f.s); strings.Contains(all, f.ownerToken) {
				t.Fatal("the token was written down")
			}
		})
	}
}

func TestPushWithPlan(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	f.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
		return []*agentapi.PlannedChange{
			{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"}},
			{Verb: "create", Resource: &agentapi.DeployResource{Kind: "volume", Name: "data"}},
			{Verb: "remove", Resource: &agentapi.DeployResource{Kind: "network", Name: "old"}},
			{Verb: "none", Resource: &agentapi.DeployResource{Kind: "network", Name: "same"}},
		}
	}
	f.write(f.clone, "compose.pkl", recipe("nginx:2"))
	f.commit(f.clone, "Use another image")
	out := f.gitOK(f.clone, f.ownerToken, "push", "-o", "plan")
	for _, want := range []string{
		"remote: ~ container app-web: recreate, restarts web",
		"remote: + volume data: create",
		"remote: - network old: remove",
		"remote: Plan: " + f.url + "/stacks/local/app?plan=1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not said: %s", want, out)
		}
	}
	if strings.Contains(out, "same") || f.host.Applies != 0 || len(f.host.PlanReqs) != 1 {
		t.Fatal(f.host.Applies, len(f.host.PlanReqs), out)
	}

	f.host.Answer, f.host.Refusal = nil, &agentapi.Refusal{Reason: "unsupported", Detail: "no such thing here"}
	f.write(f.clone, "notes.conf", "two\n")
	f.commit(f.clone, "A note")
	out = f.gitOK(f.clone, f.ownerToken, "push", "-o", "plan")
	if !strings.Contains(out, "Your push is saved, but there is no plan: ") || f.files()["notes.conf"] != "two\n" || f.host.Applies != 0 {
		t.Fatal(out)
	}

	f.write(f.clone, "notes.conf", "three\n")
	f.commit(f.clone, "A note")
	f.refused(f.clone, []string{"-o", "apply"}, "the only push option taken is plan")
}

func TestPushRefused(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	for _, c := range []struct {
		name   string
		change func(dir string)
		words  []string
	}{
		{"a name with a dot first", func(dir string) { f.write(dir, ".gitattributes", "* filter=x\n") }, []string{".gitattributes: "}},
		{"ignored files", func(dir string) { f.write(dir, ".gitignore", "*.conf\n") }, []string{".gitignore: "}},
		{"a name Brine keeps for itself", func(dir string) { f.write(dir, "meta.json", "{}\n") }, []string{"meta.json: "}},
		{"an odd folder", func(dir string) { f.write(dir, "-x/a.conf", "a\n") }, []string{"-x/a.conf: "}},
		{"a module below the top", func(dir string) { f.write(dir, "mod/a.pkl", "a = 1\n") }, []string{"mod/a.pkl: "}},
		{"a secret", func(dir string) { f.write(dir, "server.key", "made-up\n") }, []string{"server.key: the name says it holds keys or passwords"}},
		{"a secret in a commit between", func(dir string) {
			f.write(dir, "id_rsa", "made-up\n")
			f.commit(dir, "add")
			testutilRemove(f.t, filepath.Join(dir, "id_rsa"))
		}, []string{"id_rsa: the name says it holds keys or passwords", "No commit of a push may hold it."}},
		{"a link", func(dir string) {
			if err := os.Symlink("notes.conf", filepath.Join(dir, "link.conf")); err != nil {
				f.t.Fatal(err)
			}
		}, []string{"link.conf is a link"}},
		{"a submodule", func(dir string) {
			f.run(dir, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,sub")
			testutilMkdir(f.t, filepath.Join(dir, "sub"))
		}, []string{"sub is a submodule"}},
		{"an executable file", func(dir string) {
			if err := os.Chmod(filepath.Join(dir, "notes.conf"), 0o700); err != nil {
				f.t.Fatal(err)
			}
		}, []string{"notes.conf is executable"}},
		{"no recipe", func(dir string) { testutilRemove(f.t, filepath.Join(dir, "compose.pkl")) }, []string{"the entrypoint compose.pkl is not among the files"}},
		{"a deleted file", func(dir string) { testutilRemove(f.t, filepath.Join(dir, "notes.conf")) }, []string{"notes.conf is deleted by this push"}},
		{"a recipe with errors", func(dir string) { f.write(dir, "compose.pkl", proposeRecipe("5")) }, []string{"the recipe has errors", "compose.pkl:2"}},
		{"a binary recipe", func(dir string) { f.write(dir, "compose.pkl", recipe("nginx:1")+"\x00") }, []string{"compose.pkl is Pkl, which is text"}},
		{"names that differ in case", func(dir string) {
			// In the index only: a folder that folds case would hold one of the two.
			for name, from := range map[string]string{"Case.conf": "notes.conf", "case.conf": "compose.pkl"} {
				blob := strings.TrimSpace(f.gitOK(dir, "", "hash-object", "-w", from))
				f.run(dir, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+name)
			}
		}, []string{"differs only in case"}},
		{"too many files", func(dir string) {
			for n := range 130 {
				f.write(dir, fmt.Sprintf("conf/%d.conf", n), "a\n")
			}
		}, []string{"a stack keeps at most 128 files"}},
		{"too much content", func(dir string) { f.write(dir, "big.conf", strings.Repeat("a", 5<<20)) }, []string{"a stack keeps at most 128 files and 4 MiB of source"}},
		{"a pack that is too large", func(dir string) {
			data := make([]byte, 33<<20)
			_, _ = rand.Read(data)
			f.write(dir, "big.conf", string(data))
		}, []string{"the push is larger than 32 MiB"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.t = t
			f.fresh()
			c.change(f.clone)
			f.run(f.clone, "add", "--all", "--force", "--", ".", ":!sub", ":(exclude,icase)case.conf")
			f.run(f.clone, "commit", "--quiet", "-m", c.name)
			f.refused(f.clone, nil, c.words...)
		})
	}
	f.t = t
	f.fresh()
	f.write(f.clone, "notes.conf", "two\n")
	f.commit(f.clone, "A note")
	f.run(f.clone, "tag", "v1")
	f.refused(f.clone, []string{"origin", "HEAD:refs/heads/other"}, "only main is kept here")
	f.refused(f.clone, []string{"origin", "v1"}, "only main is kept here")
	f.refused(f.clone, []string{"origin", "main", "v1"}, "only main is kept here")
	f.refused(f.clone, []string{"origin", ":main"}, "main cannot be deleted")
	f.save("local/app", recipe("nginx:9"))
	f.refused(f.clone, []string{"--force"}, "a forced push is not taken")

	// Refused pushes are recorded as such.
	f.s.audit.Flush()
	refused := 0
	for line := range strings.Lines(auditFile(t, f.s)) {
		if strings.Contains(line, `"stack.update"`) && strings.Contains(line, `"refused"`) {
			refused++
		}
	}
	if refused < 20 {
		t.Errorf("%d refused pushes are recorded:\n%s", refused, auditFile(t, f.s))
	}
	if left, err := filepath.Glob(filepath.Join(f.s.Config.DataDir, "history", ".push-*")); err != nil || len(left) > 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}

func testutilRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func testutilMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestPushWhereASaveIsRefused(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	f.write(f.clone, "notes.conf", "two\n")
	f.commit(f.clone, "A note")

	f.s.deploys.Requests.Moving = func(store.StackID) error { return hostdeploy.ErrStackMoving }
	f.refused(f.clone, nil, hostdeploy.ErrStackMoving.Error(), "Do this in Brine.")
	f.s.deploys.Requests.Moving = hosttest.NotMoving

	if err := f.s.Stacks.MarkRestored(f.id, "0000"); err != nil {
		t.Fatal(err)
	}
	f.refused(f.clone, nil, "Do this in Brine.")

	// Of a Git stack it is said before anything is sent.
	repo := testutil.Repo(t, f.s.Stacks, "fromgit")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "// from a repository\n")
	if _, err := f.s.Stacks.CreateFromGit("fromgit", "", "fromgit", &store.GitSource{URL: "https://example.com/repo.git", Branch: "main"}, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
	const want = "Push to that repository instead."
	if code, _, said := f.ask(http.MethodGet, "/git/local/fromgit.git/info/refs?service=git-receive-pack", f.ownerToken, nil, nil); code == http.StatusOK || !strings.Contains(said, want) {
		t.Error(code, said)
	}
	line := strings.Repeat("1", 40) + " " + strings.Repeat("2", 40) + " refs/heads/main\x00 report-status\n"
	code, _, said := f.ask(http.MethodPost, "/git/local/fromgit.git/git-receive-pack", f.ownerToken, map[string]string{"Content-Type": receivePackType}, []byte(pkt(line)+"0000"))
	if code != http.StatusOK || !strings.Contains(said, "ng refs/heads/main This stack's files come from a Git repository.") {
		t.Error(code, said)
	}
}

func TestWhoMayPush(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	app, err := f.s.Stacks.Get(f.id)
	if err != nil {
		t.Fatal(err)
	}
	limited := func(name string, right auth.Right) string {
		t.Helper()
		limit := auth.Limit{Right: right, Stacks: []auth.BoundStack{{ID: app.ID, Name: app.Name, Made: app.CreatedAt}}}
		var secret string
		var err error
		f.asOwner(func(r *http.Request) { secret, err = f.authn.CreateLimitedToken(r, f.password, name, limit, time.Hour) })
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	const path = "/git/local/app.git/info/refs?service=git-receive-pack"
	post := map[string]string{"Content-Type": receivePackType}
	before := f.state()
	for name, token := range map[string]string{
		"a viewer":        f.token(t, "viewer", auth.RoleViewer),
		"a deployer":      f.token(t, "deployer", auth.RoleDeployer),
		"read":            limited("read", auth.RightRead),
		"plan":            limited("plan", auth.RightPlan),
		"deploy":          limited("deploy", auth.RightDeploy),
		"an agent":        f.proposeToken(t, "agent", "app"),
		"the metrics key": f.metricsKey,
	} {
		code, _, said := f.ask(http.MethodGet, path, token, nil, nil)
		if code != http.StatusForbidden || !strings.Contains(said, "This token may not change the files.") {
			t.Errorf("%s: %d %s", name, code, said)
		}
		code, _, said = f.ask(http.MethodPost, "/git/local/app.git/git-receive-pack", token, post, []byte("0000"))
		if code != http.StatusForbidden || !strings.Contains(said, "This token may not change the files.") {
			t.Errorf("%s, receive-pack: %d %s", name, code, said)
		}
	}
	bearer := map[string]string{"Authorization": "Bearer " + f.ownerToken}
	session := map[string]string{"Cookie": f.owner.cookie.String(), "X-CSRF-Token": f.owner.csrf}
	for name, header := range map[string]map[string]string{"nothing": nil, "a bearer token": bearer, "a session": session} {
		if code, _, said := f.ask(http.MethodGet, path, "", header, nil); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, code, said)
		}
		header := mergedHeader(header, post)
		if code, _, said := f.ask(http.MethodPost, "/git/local/app.git/git-receive-pack", "", header, []byte("0000")); code != http.StatusUnauthorized {
			t.Errorf("%s, receive-pack: %d %s", name, code, said)
		}
	}
	for name, token := range map[string]string{"the owner's password": f.password, "a wrong token": "brine_nothing"} {
		if code, _, said := f.ask(http.MethodGet, path, token, nil, nil); code != http.StatusUnauthorized || strings.Contains(said, token) {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
	if f.state() != before {
		t.Fatal("changed")
	}

	// A deployer may clone, and is told so only when they push.
	deployer := f.token(t, "ci", auth.RoleDeployer)
	clone := f.cloned(deployer)
	f.write(clone, "notes.conf", "two\n")
	f.commit(clone, "A note")
	if out, err := f.git(clone, deployer, "push"); err == nil || !strings.Contains(out, "remote: This token may not change the files.") {
		t.Errorf("a deployer: %v %s", err, out)
	}
	owner := f.token(t, "person", auth.RoleOwner)
	f.gitOK(clone, owner, "push")
	if f.files()["notes.conf"] != "two\n" {
		t.Fatal("an owner's token did not push")
	}
}

func mergedHeader(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range []map[string]string{a, b} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// Two pushes, and a push and a save in the browser, that meet: one of them is
// saved, and the other is told that it is behind.
func TestPushesAtOnce(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	other := f.cloned(f.ownerToken)
	f.write(f.clone, "notes.conf", "first\n")
	f.commit(f.clone, "first")
	f.write(other, "notes.conf", "second\n")
	f.commit(other, "second")
	versions := f.versions()

	// Both have been told what main is before either sends its commits.
	var both sync.WaitGroup
	both.Add(2)
	f.on(func(http.ResponseWriter, *http.Request) bool {
		both.Done()
		both.Wait()
		return false
	})
	var out [2]string
	var errs [2]error
	var done sync.WaitGroup
	for n, dir := range []string{f.clone, other} {
		done.Add(1)
		go func() {
			defer done.Done()
			out[n], errs[n] = f.git(dir, f.ownerToken, "push")
		}()
	}
	done.Wait()
	f.on(nil)
	won := 0
	if errs[0] != nil {
		won = 1
	}
	lost := 1 - won
	if errs[won] != nil || errs[lost] == nil || !strings.Contains(out[lost], "git pull --rebase") {
		t.Fatal(out, errs)
	}
	if got := f.files()["notes.conf"]; got != [2]string{"first\n", "second\n"}[won] || f.versions() != versions+1 {
		t.Fatal(got, f.versions(), out)
	}

	f.fresh()
	f.write(f.clone, "notes.conf", "pushed\n")
	f.commit(f.clone, "pushed")
	f.on(func(http.ResponseWriter, *http.Request) bool {
		f.save("local/app", recipe("nginx:7"))
		return false
	})
	said, err := f.git(f.clone, f.ownerToken, "push")
	f.on(nil)
	if err == nil || !strings.Contains(said, "git pull --rebase") {
		t.Fatal(err, said)
	}
	if files := f.files(); files["compose.pkl"] != recipe("nginx:7") || files["notes.conf"] == "pushed\n" {
		t.Fatalf("%q", files)
	}
}

// A client that leaves once it has sent its push changes nothing about it: it is
// saved, whole, or not at all.
func TestPushWhoseClientLeaves(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	f.write(f.clone, "notes.conf", "two\n")
	f.commit(f.clone, "A note")
	var body []byte
	f.on(func(w http.ResponseWriter, r *http.Request) bool {
		body, _ = io.ReadAll(r.Body)
		http.Error(w, "not now", http.StatusInternalServerError)
		return true
	})
	if out, err := f.git(f.clone, f.ownerToken, "push"); err == nil {
		t.Fatal(out)
	}
	served := make(chan struct{})
	f.on(func(w http.ResponseWriter, r *http.Request) bool {
		defer close(served)
		f.s.router.ServeHTTP(w, r)
		return true
	})
	address, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", address.Host)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequest(http.MethodPost, f.url+"/git/local/app.git/git-receive-pack", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth("anyone", f.ownerToken)
	r.Header.Set("Content-Type", receivePackType)
	if err := r.Write(connection); err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-served:
	case <-time.After(time.Minute):
		t.Fatal("the push did not end")
	}
	if got := f.files()["notes.conf"]; got != "two\n" {
		t.Fatalf("saved %q", got)
	}
	f.on(nil)
	f.gitOK(f.clone, f.ownerToken, "pull", "--ff-only")
}
