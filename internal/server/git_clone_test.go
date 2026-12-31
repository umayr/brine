//go:build linux || darwin

package server

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

const uploadPackType = "application/x-git-upload-pack-request"

// cloneFixture is a Brine that stacks can be cloned from, over a real listener.
type cloneFixture struct {
	*classFixture
	t   *testing.T
	url string
}

func newCloneFixture(t *testing.T) *cloneFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	f := &cloneFixture{classFixture: newClassFixture(t), t: t}
	testutil.OK(t, f.authn.EnableLimitedTokens(f.s.Config.DataDir))
	server := httptest.NewServer(f.s.router)
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

// save writes a stack's recipe as the owner's browser does, which keeps a
// version.
func (f *cloneFixture) save(at, content string) {
	f.t.Helper()
	r := fixtureRequest(http.MethodPut, "/web/stacks/"+at, url.Values{"pkl_content": {content}}.Encode())
	r.AddCookie(f.owner.cookie)
	r.Header.Set("X-CSRF-Token", f.owner.csrf)
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	if w.Code >= 300 || strings.Contains(w.Body.String(), "ui-alert-wrong") {
		f.t.Fatal(w.Code, w.Body.String())
	}
}

func (f *cloneFixture) stack(name, content string) *store.Stack {
	f.t.Helper()
	testutil.Create(f.t, f.s.Stacks, name, "// first\n")
	f.save("local/"+name, content)
	stack, err := f.s.Stacks.Get(store.StackID(name))
	testutil.OK(f.t, err)
	return stack
}

// git runs the real client. The token is given by a credential helper, never in
// an address.
func (f *cloneFixture) git(dir, token string, args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{
		"-c", "credential.helper=",
		"-c", `credential.helper=!f() { test "$1" = get && printf 'username=anyone\npassword=%s\n' "$TOKEN"; }; f`,
	}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.t.TempDir(), "TOKEN=" + token, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *cloneFixture) gitOK(dir, token string, args ...string) string {
	f.t.Helper()
	out, err := f.git(dir, token, args...)
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// ask sends one request with a token as the password, "" for none.
func (f *cloneFixture) ask(method, path, token string, header map[string]string, body []byte) (int, http.Header, string) {
	f.t.Helper()
	r, err := http.NewRequest(method, f.url+path, bytes.NewReader(body))
	testutil.OK(f.t, err)
	if token != "" {
		r.SetBasicAuth("anyone", token)
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	testutil.OK(f.t, err)
	defer res.Body.Close()
	said, err := io.ReadAll(res.Body)
	testutil.OK(f.t, err)
	return res.StatusCode, res.Header, string(said)
}

func refs(at string) string { return "/git/" + at + ".git/info/refs?service=git-upload-pack" }

func (f *cloneFixture) recorded(action string) (n int) {
	f.t.Helper()
	f.s.audit.Flush()
	for line := range strings.Lines(auditFile(f.t, f.s)) {
		if strings.Contains(line, `"`+action+`"`) {
			n++
		}
	}
	return n
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	testutil.OK(t, err)
	return string(data)
}

func TestCloneAndFetchWithGit(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"0", "1", "2"} {
		t.Run("protocol "+protocol, func(t *testing.T) {
			t.Parallel()
			f := newCloneFixture(t)
			f.stack("media", "// one\n")
			token := f.token(t, "ci", auth.RoleDeployer)
			dir, address := t.TempDir(), f.url+"/git/local/media.git"
			version := "protocol.version=" + protocol
			clone, shallow := filepath.Join(dir, "full"), filepath.Join(dir, "shallow")
			// Each clone and fetch is one entry, however many requests it makes.
			entries := 0
			one := func(what string) {
				t.Helper()
				entries++
				if got := f.recorded("stack.clone"); got != entries {
					t.Fatalf("after %s: %d entries, want %d\n%s", what, got, entries, auditFile(t, f.s))
				}
			}

			f.gitOK(dir, token, "-c", version, "clone", address, clone)
			one("a clone")
			if got := read(t, filepath.Join(clone, "compose.pkl")); got != "// one\n" {
				t.Fatalf("cloned %q", got)
			}
			if log := f.gitOK(clone, token, "log", "--format=%s"); log != "Saved in the browser by admin\nChanged outside Brine\n" {
				t.Fatalf("log: %q", log)
			}
			f.gitOK(dir, token, "-c", version, "clone", "--depth", "1", address, shallow)
			one("a shallow clone")
			if log := f.gitOK(shallow, token, "log", "--format=%s"); log != "Saved in the browser by admin\n" {
				t.Fatalf("shallow log: %q", log)
			}

			f.gitOK(clone, token, "-c", version, "fetch")
			one("a fetch with nothing new")

			f.save("local/media", "// two\n")
			f.gitOK(clone, token, "-c", version, "pull", "--ff-only")
			one("a fetch after a save")
			if got := read(t, filepath.Join(clone, "compose.pkl")); got != "// two\n" {
				t.Fatalf("pulled %q", got)
			}

			// A change made in the folder is in what is fetched.
			testutil.OK(t, os.WriteFile(filepath.Join(f.s.Config.DataDir, "stacks", "media", "compose.pkl"), []byte("// by hand\n"), 0o600))
			f.gitOK(clone, token, "-c", version, "pull", "--ff-only")
			one("a change outside")
			if got := read(t, filepath.Join(clone, "compose.pkl")); got != "// by hand\n" {
				t.Fatalf("pulled %q", got)
			}
			f.gitOK(shallow, token, "-c", version, "fetch", "--depth", "1")
			one("a fetch into a shallow clone")

			// Clearing makes a new repository, which a fetch follows.
			stack, err := f.s.Stacks.Get("media")
			testutil.OK(t, err)
			testutil.OK(t, f.s.versions.Clear(t.Context(), stack))
			f.gitOK(clone, token, "-c", version, "fetch")
			one("a fetch after clearing")
			if log := f.gitOK(clone, token, "log", "--format=%s", "origin/main"); log != "Changed outside Brine\n" {
				t.Fatalf("after clearing: %q", log)
			}

			// Nothing is pushed.
			f.gitOK(clone, token, "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "mine")
			out, err := f.git(clone, token, "-c", version, "push", "--force")
			if err == nil || !strings.Contains(out, "remote: Nothing can be pushed here.") {
				t.Fatalf("push: %v\n%s", err, out)
			}
			if all := auditFile(t, f.s); strings.Contains(all, token) || strings.Contains(read(t, filepath.Join(clone, ".git", "config")), token) {
				t.Fatal("the token was written down")
			}
		})
	}
}

func TestCloneOfAnOddHostAndName(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	r := fixtureRequest(http.MethodPost, "/hosts/local/name", url.Values{"name": {"My-NAS.home_1"}}.Encode())
	r.AddCookie(f.owner.cookie)
	r.Header.Set("X-CSRF-Token", f.owner.csrf)
	f.s.router.ServeHTTP(httptest.NewRecorder(), r)
	testutil.Create(t, f.s.Stacks, "0-odd_name-", "// first\n")
	f.save("My-NAS.home_1/0-odd_name-", "// odd\n")
	dir := t.TempDir()
	f.gitOK(dir, f.ownerToken, "clone", f.url+"/git/My-NAS.home_1/0-odd_name-.git", "odd")
	if got := read(t, filepath.Join(dir, "odd", "compose.pkl")); got != "// odd\n" {
		t.Fatalf("cloned %q", got)
	}
}

func TestWhoMayClone(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	media := f.stack("media", "// secret-free\n")
	other := f.stack("other", "// other\n")
	limited := func(name string, right auth.Right, stacks ...*store.Stack) string {
		t.Helper()
		limit := auth.Limit{Right: right, All: len(stacks) == 0}
		for _, s := range stacks {
			limit.Stacks = append(limit.Stacks, auth.BoundStack{ID: s.ID, Name: s.Name, Made: s.CreatedAt})
		}
		var secret string
		err := errors.New("not admitted")
		f.asOwner(func(r *http.Request) { secret, err = f.authn.CreateLimitedToken(r, f.password, name, limit, time.Hour) })
		testutil.OK(t, err)
		return secret
	}

	for name, token := range map[string]string{
		"a deployer":         f.token(t, "deployer", auth.RoleDeployer),
		"an owner":           f.token(t, "owner", auth.RoleOwner),
		"the API token":      f.ownerToken,
		"plan of the stack":  limited("plan", auth.RightPlan, media),
		"deploy of it":       limited("deploy", auth.RightDeploy, media),
		"plan of all stacks": limited("plan-all", auth.RightPlan),
	} {
		if code, _, said := f.ask(http.MethodGet, refs("local/media"), token, nil, nil); code != http.StatusOK {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}

	for name, token := range map[string]string{
		"a viewer":          f.token(t, "viewer", auth.RoleViewer),
		"read of the stack": limited("read", auth.RightRead, media),
		"read of all":       limited("read-all", auth.RightRead),
		"an agent":          f.proposeToken(t, "agent", "media"),
		"the metrics key":   f.metricsKey,
	} {
		for _, path := range []string{refs("local/media"), "/git/local/media.git/HEAD"} {
			code, _, said := f.ask(http.MethodGet, path, token, nil, nil)
			if code != http.StatusForbidden || strings.Contains(said, "secret-free") {
				t.Errorf("%s, %s: %d %s", name, path, code, said)
			}
		}
		code, _, said := f.ask(http.MethodPost, "/git/local/media.git/git-upload-pack", token, map[string]string{"Content-Type": uploadPackType}, []byte("0000"))
		if code != http.StatusForbidden {
			t.Errorf("%s, upload-pack: %d %s", name, code, said)
		}
	}

	// A stack that is not the token's is one that is not there.
	for name, token := range map[string]string{"plan": limited("only-other", auth.RightPlan, other), "read": limited("read-other", auth.RightRead, other)} {
		theirs, _, said := f.ask(http.MethodGet, refs("local/media"), token, nil, nil)
		absent, _, saidAbsent := f.ask(http.MethodGet, refs("local/absent"), token, nil, nil)
		if theirs != http.StatusNotFound || absent != theirs || said != saidAbsent {
			t.Errorf("%s: %d %q and %d %q", name, theirs, said, absent, saidAbsent)
		}
	}
	// As one that is not there is answered to a token that reaches all.
	_, _, unlisted := f.ask(http.MethodGet, refs("local/media"), limited("x", auth.RightPlan, other), nil, nil)
	for _, path := range []string{refs("local/absent"), refs("nowhere/media")} {
		if code, _, said := f.ask(http.MethodGet, path, f.ownerToken, nil, nil); code != http.StatusNotFound || said != unlisted {
			t.Errorf("%s: %d %q, want %q", path, code, said, unlisted)
		}
	}

	// Without a token: asked for one, and nothing is recorded.
	before := auditFile(t, f.s)
	bearer := map[string]string{"Authorization": "Bearer " + f.ownerToken}
	session := map[string]string{"Cookie": f.owner.cookie.String(), "X-CSRF-Token": f.owner.csrf}
	for name, header := range map[string]map[string]string{"nothing": nil, "a bearer token": bearer, "a session": session} {
		for _, path := range []string{refs("local/media"), refs("local/absent"), "/git/local/media.git/HEAD"} {
			code, got, _ := f.ask(http.MethodGet, path, "", header, nil)
			if code != http.StatusUnauthorized || got.Get("WWW-Authenticate") != `Basic realm="Brine"` {
				t.Errorf("%s, %s: %d %v", name, path, code, got)
			}
		}
		if code, _, _ := f.ask(http.MethodPost, "/git/local/media.git/git-upload-pack", "", header, []byte("0000")); code != http.StatusUnauthorized {
			t.Errorf("%s, upload-pack: %d", name, code)
		}
	}
	if auditFile(t, f.s) != before {
		t.Error("asking for a token was recorded")
	}
	for name, token := range map[string]string{"the owner's password": f.password, "a wrong token": "brine_nothing", "the session's ID": f.owner.cookie.Value} {
		if code, _, said := f.ask(http.MethodGet, refs("local/media"), token, nil, nil); code != http.StatusUnauthorized || strings.Contains(said, token) {
			t.Errorf("%s: %d %s", name, code, said)
		}
	}
	if all := auditFile(t, f.s); all == before || strings.Contains(all, f.password) || strings.Contains(all, "brine_nothing") {
		t.Error("a wrong token is not recorded, or a secret is:", all)
	}

	out, err := f.git(t.TempDir(), "brine_nothing", "clone", f.url+"/git/local/media.git")
	if err == nil || !strings.Contains(out, "Authentication failed") {
		t.Errorf("a wrong token: %v %s", err, out)
	}
	out, err = f.git(t.TempDir(), f.token(t, "looks", auth.RoleViewer), "clone", f.url+"/git/local/media.git")
	if err == nil || !strings.Contains(out, "remote: This token may not read the files.") {
		t.Errorf("a viewer: %v %s", err, out)
	}
}

func TestCloneAddressesAreOnlyTheTwo(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	f.stack("media", "// here\n")
	token := f.ownerToken
	upload := map[string]string{"Content-Type": uploadPackType}

	for name, path := range map[string]string{
		"dots":                "/git/local/../media.git/info/refs?service=git-upload-pack",
		"encoded dots":        "/git/%2e%2e/media.git/info/refs?service=git-upload-pack",
		"encoded slashes":     "/git/local/media.git%2F..%2F..%2Fmedia.git/info/refs?service=git-upload-pack",
		"a slash in the name": "/git/local/..%2Fmedia.git/info/refs?service=git-upload-pack",
		"a slash in the host": "/git/local%2F..%2Flocal/media.git/info/refs?service=git-upload-pack",
		"no .git":             "/git/local/media/info/refs?service=git-upload-pack",
		"the dumb protocol":   "/git/local/media.git/info/refs",
		"a file of Git":       "/git/local/media.git/objects/info/packs",
		"a push":              "/git/local/media.git/info/refs?service=git-receive-pack",
		"the root":            "/git/",
		"another service":     "/git/local/media.git/info/refs?service=git-upload-archive",
		"into the rest of it": "/git/local/media.git/info/refs/../../../../settings",
		"and out of it again": "/git/..%2Fsettings",
	} {
		for who, secret := range map[string]string{"a token": token, "a session": ""} {
			header := map[string]string{}
			if secret == "" {
				header["Cookie"] = f.owner.cookie.String()
			}
			code, _, said := f.ask(http.MethodGet, path, secret, header, nil)
			if code == http.StatusOK || strings.Contains(said, "refs/heads") {
				t.Errorf("%s with %s: %d %s", name, who, code, said)
			}
		}
	}
	code, _, said := f.ask(http.MethodPost, "/git/local/media.git/git-receive-pack", token, map[string]string{"Content-Type": "application/x-git-receive-pack-request"}, []byte("0000"))
	if code != http.StatusForbidden || !strings.Contains(said, "Nothing can be pushed") {
		t.Errorf("receive-pack: %d %s", code, said)
	}

	// Too much, also once it is unpacked.
	var bomb bytes.Buffer
	zip := gzip.NewWriter(&bomb)
	_, err := zip.Write(make([]byte, 8<<20))
	testutil.OK(t, errors.Join(err, zip.Close()))
	gzipped := map[string]string{"Content-Type": uploadPackType, "Content-Encoding": "gzip"}
	for name, send := range map[string]struct {
		header map[string]string
		body   []byte
		want   int
	}{
		"a large body":         {upload, make([]byte, 3<<20), http.StatusRequestEntityTooLarge},
		"a large gzipped body": {gzipped, bomb.Bytes(), http.StatusRequestEntityTooLarge},
		"not gzip":             {gzipped, []byte("0000"), http.StatusBadRequest},
		"no pkt-lines":         {upload, []byte("zzzz"), http.StatusBadRequest},
		"another command":      {upload, []byte("0018command=object-info\n0000"), http.StatusBadRequest},
		"another type":         {map[string]string{"Content-Type": "text/plain"}, []byte("0000"), http.StatusUnsupportedMediaType},
	} {
		if code, _, said := f.ask(http.MethodPost, "/git/local/media.git/git-upload-pack", token, send.header, send.body); code != send.want {
			t.Errorf("%s: %d %s, want %d", name, code, said, send.want)
		}
	}

	// A commit that main does not reach is not sent.
	repositories, err := filepath.Glob(filepath.Join(f.s.Config.DataDir, "history", "media-*", "1"))
	testutil.OK(t, err)
	stray := exec.Command("git", "--git-dir="+repositories[0], "commit-tree", "-m", "stray", "main^{tree}")
	stray.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}
	id, err := stray.Output()
	testutil.OK(t, err)
	want := "want " + strings.TrimSpace(string(id))
	for _, header := range []map[string]string{upload, {"Content-Type": uploadPackType, "Git-Protocol": "version=2"}} {
		body := pkt(want+"\n") + "0000" + pkt("done\n")
		if header["Git-Protocol"] != "" {
			body = pkt("command=fetch\n") + "0001" + pkt(want+"\n") + pkt("done\n") + "0000"
		}
		code, _, said := f.ask(http.MethodPost, "/git/local/media.git/git-upload-pack", token, header, []byte(body))
		if code != http.StatusOK || !strings.Contains(said, "ERR The history was cleared") || strings.Contains(said, "PACK") {
			t.Errorf("a stray commit: %d %q", code, said)
		}
	}
}

func pkt(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }

func TestCloneIsOffUntilSwitchedOn(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	f.stack("media", "// here\n")
	testutil.OK(t, f.s.switches.Turn(switches.CloneWithGit, false))
	before := auditFile(t, f.s)
	for _, token := range []string{"", "brine_nothing", f.ownerToken} {
		for _, path := range []string{refs("local/media"), "/git/local/media.git/HEAD", "/git/"} {
			if code, _, _ := f.ask(http.MethodGet, path, token, map[string]string{"Cookie": f.owner.cookie.String()}, nil); code != http.StatusNotFound {
				t.Errorf("GET %s: %d", path, code)
			}
		}
		if code, _, _ := f.ask(http.MethodPost, "/git/local/media.git/git-upload-pack", token, nil, []byte("0000")); code != http.StatusNotFound {
			t.Errorf("upload-pack: %d", code)
		}
	}
	if auditFile(t, f.s) != before {
		t.Error("what is not there was recorded")
	}

	// Only the owner switches it on, in Settings, with the password.
	turn := func(form url.Values) int {
		r := fixtureRequest(http.MethodPost, "/settings/switches/clone-with-git", form.Encode())
		r.AddCookie(f.owner.cookie)
		r.Header.Set("X-CSRF-Token", f.owner.csrf)
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		return w.Code
	}
	page := func() string {
		r := fixtureRequest(http.MethodGet, "/settings/git", "")
		r.AddCookie(f.owner.cookie)
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		return w.Body.String()
	}
	if strings.Contains(page(), "git-clone-how") {
		t.Error("the address is shown while off")
	}
	if code := turn(url.Values{"on": {"on"}}); code == http.StatusSeeOther || f.s.on(switches.CloneWithGit) {
		t.Fatal("on without the password:", code)
	}
	if code := turn(url.Values{"on": {"on"}, "password": {f.password}}); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	if said := page(); !strings.Contains(said, "/git/HOST/STACK.git") || !strings.Contains(said, `href="/settings/tokens"`) {
		t.Error("the address is not shown")
	}
	if code, _, _ := f.ask(http.MethodGet, refs("local/media"), f.ownerToken, nil, nil); code != http.StatusOK {
		t.Error(code)
	}
}

func TestCloneNeedsATokenWhereSignInIsOff(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.DataDir, cfg.NoAuth = t.TempDir(), true
	on := true
	for name, file := range map[string]*settingsfile.File{"by default": {}, "set by the file": {CloneWithGit: &on}} {
		s := newServer(t, Deps{Config: cfg, Auth: testutil.Auth(t, auth.Config{NoAuth: true}), Settings: file})
		want := http.StatusNotFound
		if file.CloneWithGit != nil {
			want = http.StatusUnauthorized
		}
		for _, token := range []string{"", "brine_anything"} {
			r := httptest.NewRequest(http.MethodGet, "http://localhost"+refs("local/media"), nil)
			if token != "" {
				r.SetBasicAuth("x", token)
			}
			w := httptest.NewRecorder()
			s.router.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%s with %q: %d", name, token, w.Code)
			}
		}
	}
}

func TestWhatCannotBeCloned(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	testutil.Create(t, f.s.Stacks, "unsaved", "// never kept\n")
	repo := testutil.Repo(t, f.s.Stacks, "fromgit")
	testutil.Write(t, filepath.Join(repo, "compose.pkl"), "// from a repository\n")
	_, err := f.s.Stacks.CreateFromGit("fromgit", "", "fromgit", &store.GitSource{URL: "https://example.com/repo.git", Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	for at, want := range map[string]string{
		"local/unsaved": "No version of this stack's files is kept yet.",
		"local/fromgit": "This stack's files come from a Git repository.",
	} {
		out, err := f.git(t.TempDir(), f.ownerToken, "clone", f.url+"/git/"+at+".git")
		if err == nil || !strings.Contains(out, "remote: "+want) {
			t.Errorf("%s: %v\n%s", at, err, out)
		}
	}
	if kept, err := f.s.versions.List(t.Context(), mustStack(t, f, "unsaved"), 0, -1); err != nil || len(kept) != 0 {
		t.Error("asking kept a version", kept, err)
	}

	// What cannot be kept as it is now is not passed off as the stack.
	f.stack("linked", "// here\n")
	file := filepath.Join(f.s.Config.DataDir, "stacks", "linked", "compose.pkl")
	testutil.OK(t, errors.Join(os.Remove(file), os.Symlink("/etc/hosts", file)))
	if code, _, said := f.ask(http.MethodGet, refs("local/linked"), f.ownerToken, nil, nil); code != http.StatusInternalServerError || !strings.Contains(said, "nothing was sent") {
		t.Error(code, said)
	}

	// Without a Git that runs, there is no history.
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	off := newServer(t, Deps{Config: cfg, Auth: testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password", APIToken: "synthetic-api-token"}), Git: &gitpkg.Runner{Binary: "/nonexistent/git"}})
	testutil.OK(t, off.switches.Turn(switches.CloneWithGit, true))
	testutil.Create(t, off.Stacks, "media", "// here\n")
	r := httptest.NewRequest(http.MethodGet, refs("local/media"), nil)
	r.SetBasicAuth("x", "synthetic-api-token")
	w := httptest.NewRecorder()
	off.router.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Body.String(), "No versions of the files are kept:") {
		t.Error(w.Code, w.Body.String())
	}
}

func mustStack(t *testing.T, f *cloneFixture, name string) *store.Stack {
	t.Helper()
	stack, err := f.s.Stacks.Get(store.StackID(name))
	testutil.OK(t, err)
	return stack
}

// stall asks for everything and reads only the first bytes of the answer, so
// that the server is left writing.
func (f *cloneFixture) stall(at, tip string) net.Conn {
	f.t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
	testutil.OK(f.t, err)
	f.t.Cleanup(func() { _ = conn.Close() })
	testutil.OK(f.t, conn.(*net.TCPConn).SetReadBuffer(4<<10))
	body := pkt("want "+tip+"\n") + "0000" + pkt("done\n")
	auth := base64.StdEncoding.EncodeToString([]byte("x:" + f.ownerToken))
	_, err = fmt.Fprintf(conn, "POST /git/%s.git/git-upload-pack HTTP/1.1\r\nHost: brine\r\nAuthorization: Basic %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", at, auth, uploadPackType, len(body), body)
	testutil.OK(f.t, err)
	testutil.OK(f.t, conn.SetReadDeadline(time.Now().Add(30*time.Second)))
	head := make([]byte, 12)
	_, err = io.ReadFull(conn, head)
	testutil.OK(f.t, err)
	if string(head) != "HTTP/1.1 200" {
		f.t.Fatalf("%q", head)
	}
	return conn
}

func TestAStalledCloneBlocksNoSave(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	// Text that Git cannot make much smaller, to fill what a socket holds.
	large := func() string {
		noise := make([]byte, 2<<20)
		_, _ = rand.Read(noise)
		return "// " + base64.StdEncoding.EncodeToString(noise) + "\n"
	}
	stack := f.stack("media", large())
	for range 3 {
		f.save("local/media", large())
	}
	dir := t.TempDir()
	f.gitOK(dir, f.ownerToken, "clone", "--depth", "1", f.url+"/git/local/media.git", "c")
	tip := strings.TrimSpace(f.gitOK(filepath.Join(dir, "c"), f.ownerToken, "rev-parse", "HEAD"))

	var stalled []net.Conn
	for range 8 {
		stalled = append(stalled, f.stall("local/media", tip))
	}
	if code, _, said := f.ask(http.MethodGet, refs("local/media"), f.ownerToken, nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("a ninth at once: %d %.200s", code, said)
	}
	versions := func() int {
		kept, err := f.s.versions.List(t.Context(), stack, 0, -1)
		testutil.OK(t, err)
		return len(kept)
	}
	before, started := versions(), time.Now()
	f.save("local/media", "// saved while clients stall\n")
	if took := time.Since(started); took > 2*time.Second || versions() != before+1 {
		t.Fatalf("the save took %v and left %d versions of %d", took, versions(), before+1)
	}
	testutil.OK(t, f.s.versions.Clear(t.Context(), stack))

	// Clients that go give their places back.
	for _, conn := range stalled {
		testutil.OK(t, conn.Close())
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, _, _ := f.ask(http.MethodGet, refs("local/media"), f.ownerToken, nil, nil)
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the places of clients that left are still taken:", code)
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.gitOK(dir, f.ownerToken, "clone", f.url+"/git/local/media.git", "after")
}

func TestWrongTokensAreHeldBack(t *testing.T) {
	t.Parallel()
	f := newCloneFixture(t)
	f.stack("media", "// here\n")
	// Right ones do not count.
	for range 25 {
		if code, _, said := f.ask(http.MethodGet, refs("local/media"), f.ownerToken, nil, nil); code != http.StatusOK {
			t.Fatal(code, said)
		}
	}
	for range 20 {
		if code, _, _ := f.ask(http.MethodGet, refs("local/media"), "brine_nothing", nil, nil); code != http.StatusUnauthorized {
			t.Fatal(code)
		}
	}
	for _, token := range []string{"brine_nothing", f.ownerToken} {
		if code, _, _ := f.ask(http.MethodGet, refs("local/media"), token, nil, nil); code != http.StatusTooManyRequests {
			t.Error(code)
		}
	}
	// The password still signs in from there: a machine with an old token keeps
	// nobody beside it out.
	form := url.Values{"user": {"admin"}, "password": {f.password}}.Encode()
	if code, _, _ := f.ask(http.MethodPost, "/login", "", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, []byte(form)); code != http.StatusSeeOther {
		t.Error("login:", code)
	}
}
