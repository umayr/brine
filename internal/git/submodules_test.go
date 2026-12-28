//go:build linux || darwin

package git

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// site is a Git server over https with repositories that a test pushes to.
type site struct {
	t        *testing.T
	root     string
	url      string
	redirect map[string]string // path prefix → where to
	private  bool
	mu       sync.Mutex
	asked    []string // paths
	auth     []string
}

func newSite(t *testing.T) *site {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := &site{t: t, root: t.TempDir(), redirect: map[string]string{}}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + s.root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.URL.Path)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		for from, to := range s.redirect {
			if after, ok := strings.CutPrefix(r.URL.Path, from); ok {
				http.Redirect(w, r, to+after+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
				return
			}
		}
		if _, password, _ := r.BasicAuth(); s.private && password != testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GIT_SSL_NO_VERIFY", "1") // synthetic certificates
	s.url = server.URL
	return s
}

func (s *site) host() string { return strings.TrimPrefix(s.url, "https://") }

// asks counts the requests for name so far.
func (s *site) asks(name string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.asked {
		if strings.HasPrefix(p, "/"+name) {
			n++
		}
	}
	return n
}

type gitlink struct{ path, commit, url string }

// push makes the next commit of name.git hold exactly files and links.
func (s *site) push(name string, files map[string]string, links ...gitlink) string {
	s.t.Helper()
	work := filepath.Join(s.root, name+"-work")
	if missing(work) {
		gitIn(s.t, s.root, "init", "--quiet", "--bare", "--initial-branch=main", name+".git")
		gitIn(s.t, s.root, "init", "--quiet", "--initial-branch=main", work)
	}
	gitIn(s.t, work, "read-tree", "--empty")
	gitIn(s.t, work, "clean", "-fdxq")
	for file, text := range files {
		put(s.t, filepath.Join(work, file), text)
		gitIn(s.t, work, "add", "-f", "--", file)
	}
	var modules strings.Builder
	for i, l := range links {
		fmt.Fprintf(&modules, "[submodule \"m%d\"]\n\tpath = %s\n\turl = %s\n", i, l.path, l.url)
		gitIn(s.t, work, "update-index", "--add", "--cacheinfo", "160000,"+l.commit+","+l.path)
	}
	if _, own := files[".gitmodules"]; !own && len(links) > 0 {
		put(s.t, filepath.Join(work, ".gitmodules"), modules.String())
		gitIn(s.t, work, "add", ".gitmodules")
	}
	gitIn(s.t, work, "commit", "--quiet", "--allow-empty", "-m", "change")
	gitIn(s.t, work, "push", "--quiet", "--force", filepath.Join(s.root, name+".git"), "HEAD:main")
	return strings.TrimSpace(gitCmd(s.t, work, "rev-parse", "HEAD"))
}

func fetching(t *testing.T, hosts ...string) *Runner {
	t.Helper()
	isolate(t)
	r := New()
	r.Settings = OpenSettings(t.TempDir())
	if err := r.Settings.Save(Settings{SubmoduleHosts: hosts}); err != nil {
		t.Fatal(err)
	}
	r.Credentials = gitcred.Open(t.TempDir())
	return r
}

func tracked(t *testing.T, r *Runner, dir, folder string) []string {
	t.Helper()
	files, err := r.TrackedFiles(context.Background(), dir, folder)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func TestSubmodulesFollowTheirCommit(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	inner := s.push("inner", map[string]string{"deep": "deep"})
	lib := s.push("lib", map[string]string{"a": "a1", "gone": "x"}, gitlink{"in", inner, "../inner.git"})
	s.push("app", map[string]string{"web/compose.pkl": "1", "other/x": "x"},
		gitlink{"web/lib", lib, "../lib.git"}, gitlink{"other/lib", lib, "https://elsewhere.invalid/lib.git"})
	ctx := WithSubmodules(context.Background(), "./web/")
	dir := filepath.Join(t.TempDir(), "app")
	if err := r.Clone(ctx, s.url+"/app.git", "main", dir); err != nil {
		t.Fatal(err)
	}
	// The one outside the folder is not fetched, so where it is does not matter.
	want := []string{"compose.pkl", "lib/.gitmodules", "lib/a", "lib/gone", "lib/in/deep"}
	if got := tracked(t, r, dir, "web"); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	list, err := r.Submodules(dir, "web")
	if err != nil || len(list) != 2 || list[0].Path != "web/lib" || list[0].Commit != lib || list[1].Path != "web/lib/in" || list[1].Commit != inner {
		t.Fatal(list, err)
	}
	if err := r.Unfetched(ctx, dir, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.Unfetched(ctx, dir, "other"); err == nil {
		t.Fatal("a submodule that is not there may be deployed")
	}
	if dirty, err := r.HasChanges(ctx, dir); err != nil || dirty {
		t.Fatal("the checkout is not clean", err)
	}

	// Nothing new: no submodule is asked for again.
	before := s.asks("lib")
	if changed, err := r.Pull(ctx, dir); err != nil || changed || s.asks("lib") != before {
		t.Fatal(changed, err)
	}

	lib2 := s.push("lib", map[string]string{"a": "a2", "b": "b"})
	s.push("app", map[string]string{"web/compose.pkl": "1"}, gitlink{"web/lib", lib2, "../lib.git"})
	if changed, err := r.Pull(ctx, dir); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if got := tracked(t, r, dir, "web"); !slices.Equal(got, []string{"compose.pkl", "lib/a", "lib/b"}) || read(t, filepath.Join(dir, "web/lib/a")) != "a2" {
		t.Fatal(got)
	}
	for _, gone := range []string{"web/lib/gone", "web/lib/in"} {
		if !missing(filepath.Join(dir, gone)) {
			t.Error(gone, "is still there")
		}
	}
	if stores, _ := filepath.Glob(filepath.Join(modulesDir(dir), "*.git")); len(stores) != 1 {
		t.Error("stores that nothing uses are kept:", stores)
	}

	// An edit of a submodule's file is kept, and blocks a pull that deploys.
	put(t, filepath.Join(dir, "web/lib/a"), "edited")
	if _, err := r.Pull(ctx, dir); err == nil {
		t.Fatal("pulled over an edit")
	}
	lib3 := s.push("lib", map[string]string{"a": "a3"})
	s.push("app", map[string]string{"web/compose.pkl": "2"}, gitlink{"web/lib", lib3, "../lib.git"})
	if _, err := r.Pull(KeepEdits(ctx), dir); err == nil || read(t, filepath.Join(dir, "web/lib/a")) != "edited" || read(t, filepath.Join(dir, "web/compose.pkl")) != "1" {
		t.Fatal("the edit is gone, or half of the pull happened", err)
	}
	put(t, filepath.Join(dir, "web/lib/a"), "a2")
	// So does a file of a container's where a new one would be.
	lib4 := s.push("lib", map[string]string{"a": "a4", "data": "4"})
	s.push("app", map[string]string{"web/compose.pkl": "2"}, gitlink{"web/lib", lib4, "../lib.git"})
	put(t, filepath.Join(dir, "web/lib/data"), "mine")
	if _, err := r.Pull(KeepEdits(ctx), dir); err == nil || read(t, filepath.Join(dir, "web/lib/data")) != "mine" {
		t.Fatal("a file that Git does not track is gone", err)
	}
	if err := os.Remove(filepath.Join(dir, "web/lib/data")); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.Pull(KeepEdits(ctx), dir); err != nil || !changed || read(t, filepath.Join(dir, "web/lib/a")) != "a4" {
		t.Fatal(changed, err)
	}

	// Turned off, they go, and the stack cannot be deployed without them.
	if changed, err := r.Pull(context.Background(), dir); err != nil || !changed || !missing(filepath.Join(dir, "web/lib/a")) {
		t.Fatal(changed, err)
	}
	if err := r.Unfetched(ctx, dir, "web"); err == nil {
		t.Fatal("a submodule that is not there may be deployed")
	}
	if changed, err := r.Pull(ctx, dir); err != nil || !changed || r.Unfetched(ctx, dir, "web") != nil {
		t.Fatal(changed, err)
	}
	// A submodule becomes a folder of the repository's own, and one again.
	s.push("app", map[string]string{"web/compose.pkl": "2", "web/lib/a": "own"})
	if _, err := r.Pull(ctx, dir); err != nil || read(t, filepath.Join(dir, "web/lib/a")) != "own" {
		t.Fatal(err)
	}
	s.push("app", map[string]string{"web/compose.pkl": "2"}, gitlink{"web/lib", lib4, "../lib.git"})
	if _, err := r.Pull(ctx, dir); err != nil || read(t, filepath.Join(dir, "web/lib/a")) != "a4" {
		t.Fatal(err)
	}
}

func TestSubmoduleThatFailsLeavesTheCheckout(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	s.push("app", map[string]string{"compose.pkl": "1"})
	ctx := WithSubmodules(context.Background(), "")
	dir := filepath.Join(t.TempDir(), "app")
	if err := r.Clone(ctx, s.url+"/app.git", "main", dir); err != nil {
		t.Fatal(err)
	}
	s.push("app", map[string]string{"compose.pkl": "2"}, gitlink{"lib", strings.Repeat("1", 40), s.url + "/none.git"})
	_, err := r.Pull(ctx, dir)
	var module *SubmoduleError
	if !errors.As(err, &module) || module.Path != "lib" || module.Why == "" || read(t, filepath.Join(dir, "compose.pkl")) != "1" {
		t.Fatal(err)
	}
	// A stack is not made either, and says why.
	st, err := testutil.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = CreateStack(context.Background(), st, r, "", "app", &store.GitSource{URL: s.url + "/app.git", Branch: "main", Submodules: true}, "compose.pkl")
	if !strings.Contains(CreateFailure(err), "submodule lib") {
		t.Fatal(CreateFailure(err))
	}
}

// Each kind of hole that Git's own submodules have had.
func TestHostileSubmodules(t *testing.T) {
	s := newSite(t)
	other := newSite(t)
	r := fetching(t)
	lib := s.push("lib", map[string]string{"a": "a"})
	other.push("lib", map[string]string{"a": "a"})
	s.redirect["/away.git"] = other.url + "/lib.git"
	s.redirect["/short/"] = s.url + "/short.git/"
	s.push("short", map[string]string{"a": "a"})
	local := filepath.Join(s.root, "lib.git")

	for name, url := range map[string]string{
		"CVE-2018-17456 option as address":     "-u./payload",
		"CVE-2017-1000117 option as ssh host":  "ssh://-oProxyCommand=touch${IFS}x/lib",
		"CVE-2017-1000117 option as scp host":  "-oProxyCommand=x:lib",
		"option as path":                       "git@" + s.host() + ":-lib",
		"CVE-2020-5260 newline for the helper": s.url + "/lib.git%0ahost=example.invalid",
		"CVE-2020-11008 no host":               "https:///lib.git",
		"CVE-2022-39253 local path":            local,
		"file address":                         "file://" + local,
		"command as transport":                 "ext::sh -c touch% x",
		"remote helper":                        "https::" + s.url + "/lib.git",
		"plain http":                           strings.Replace(s.url, "https", "http", 1) + "/lib.git",
		"git protocol":                         "git://" + s.host() + "/lib.git",
		"password in it":                       strings.Replace(s.url, "https://", "https://u:synthetic@", 1) + "/lib.git",
		"above the host":                       "../../../lib.git",
		"another host":                         other.url + "/lib.git",
		"redirect to another host":             s.url + "/away.git",
		"ssh without a saved key":              "ssh://git@" + s.host() + "/lib.git",
		"no address":                           "",
	} {
		t.Run(name, func(t *testing.T) {
			s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"lib", lib, `"` + url + `"`})
			dir := filepath.Join(t.TempDir(), "app")
			err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", dir)
			var module *SubmoduleError
			if !errors.As(err, &module) || strings.Contains(err.Error(), "synthetic") {
				t.Fatal("not refused, or not in words that may be shown:", err)
			}
			if name != "redirect to another host" && strings.Contains(err.Error(), "git fetch") {
				t.Fatal("only Git itself refused it:", err)
			}
			if !missing(filepath.Join(dir, "lib", "a")) {
				t.Fatal("its files are there")
			}
			t.Log(err)
		})
	}
	if n := len(other.asked); n != 0 {
		t.Fatalf("a host that is not allowed got %d requests", n)
	}

	// A repository in a folder has no host, which allows no address without one.
	for _, url := range []string{"file://" + local, local, "http://" + s.host() + "/lib.git", s.url + "/lib.git"} {
		s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"lib", lib, url})
		var module *SubmoduleError
		err := r.Clone(WithSubmodules(context.Background(), ""), filepath.Join(s.root, "app.git"), "main", filepath.Join(t.TempDir(), "app"))
		if !errors.As(err, &module) || strings.Contains(err.Error(), "git fetch") {
			t.Error(url, err)
		}
	}

	for name, at := range map[string]string{
		"CVE-2018-11235 out of the checkout": "../lib",
		"CVE-2019-1387 inside .git":          ".git/modules/lib",
		"case of .git":                       "x/.GIT/hooks",
		"short name of .git":                 "GIT~1/hooks",
		"CVE-2014-9390 ignored characters":   ".g\u200cit/hooks",
		"CVE-2025-48384 carriage return":     "lib\r",
		"backslash":                          `lib\..\..\x`,
		"stream":                             ".git::$INDEX_ALLOCATION/x",
		"option":                             "-lib",
		"absolute":                           "/tmp/lib",
		"trailing dot":                       ".git./hooks",
	} {
		if checkModulePath(at) == nil {
			t.Error(name, "is taken")
		}
	}
	for _, at := range []string{"lib", "a b/c.d", "vendor/.github", "ünï/x"} {
		if err := checkModulePath(at); err != nil {
			t.Error(at, err)
		}
	}
}

// CVE-2023-29007, CVE-2024-32002 and CVE-2021-21300: a link on the way to the
// submodule, so that its files land elsewhere, such as in .git.
func TestSubmoduleBehindALink(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	lib := s.push("lib", map[string]string{"post-checkout": "#!/bin/sh\ntouch ran"})
	s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"a/hooks", lib, "../lib.git"})
	dir := filepath.Join(t.TempDir(), "app")
	if err := r.Clone(context.Background(), s.url+"/app.git", "main", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Pull(KeepEdits(WithSubmodules(context.Background(), "")), dir); err == nil || !missing(filepath.Join(dir, ".git/hooks/post-checkout")) {
		t.Fatal("written through a link", err)
	}
	if list, err := r.Submodules(dir, ""); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}

	// CVE-2018-11235 and others: .gitmodules is itself a link.
	work := filepath.Join(s.root, "app-work")
	if err := os.Remove(filepath.Join(work, ".gitmodules")); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(work, "elsewhere"), "[submodule \"x\"]\n\tpath = a/hooks\n\turl = ../lib.git\n")
	if err := os.Symlink("elsewhere", filepath.Join(work, ".gitmodules")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, work, "add", ".gitmodules", "elsewhere")
	gitIn(t, work, "commit", "-m", "link")
	gitIn(t, work, "push", filepath.Join(s.root, "app.git"), "HEAD:main")
	if err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", filepath.Join(t.TempDir(), "app")); err == nil {
		t.Fatal("read .gitmodules through a link")
	}
}

func TestSubmoduleRunsNothing(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	ran := filepath.Join(t.TempDir(), "ran")
	// The user's own configuration would run a filter, and a template a hook.
	template := t.TempDir()
	put(t, filepath.Join(template, "hooks/post-checkout"), "#!/bin/sh\ntouch "+ran)
	if err := os.Chmod(filepath.Join(template, "hooks/post-checkout"), 0o700); err != nil {
		t.Fatal(err)
	}
	lib := s.push("lib", map[string]string{"a": "a", ".gitattributes": "a filter=f\n"})
	s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"lib", lib, "../lib.git"})
	put(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[init]\n\ttemplateDir = "+template+"\n[filter \"f\"]\n\tsmudge = touch "+ran+" && cat\n\trequired = true\n")
	dir := filepath.Join(t.TempDir(), "app")
	if err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", dir); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "lib/a")) != "a" || !missing(ran) {
		t.Fatal("a filter or hook ran")
	}
}

func TestSubmoduleCredentialAndHosts(t *testing.T) {
	s, other := newSite(t), newSite(t)
	r := fetching(t, other.host())
	s.private = true
	entry, err := gitcred.NewHTTPS(s.host(), testUser, testToken)
	if err == nil {
		err = r.Credentials.Save(entry)
	}
	if err != nil {
		t.Fatal(err)
	}
	lib := s.push("lib", map[string]string{"a": "a"})
	public := other.push("public", map[string]string{"b": "b"})
	s.redirect["/old/lib/"] = s.url + "/lib.git/"
	s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"lib", lib, "../lib.git"}, gitlink{"public", public, other.url + "/public.git"})
	dir := filepath.Join(t.TempDir(), "app")
	if err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", dir); err != nil {
		t.Fatal(err)
	}
	if got := tracked(t, r, dir, ""); !slices.Equal(got, []string{".gitmodules", "compose.pkl", "lib/a", "public/b"}) {
		t.Fatal(got)
	}
	if i := slices.IndexFunc(other.auth, func(a string) bool { return a != "" }); i >= 0 {
		t.Fatal("another host was sent a credential")
	}
	// The short address of a forge leads to the one that ends in .git.
	s.redirect["/lib/"] = s.url + "/lib.git/"
	s.push("app", map[string]string{"compose.pkl": "1"}, gitlink{"lib", lib, s.url + "/lib"})
	if err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", filepath.Join(t.TempDir(), "app")); err != nil {
		t.Fatal(err)
	}
	if text := gitCmd(t, dir, "config", "--list", "--show-origin"); strings.Contains(text, testToken) {
		t.Fatal("the checkout keeps the credential")
	}
}

func TestSubmoduleLimits(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	clone := func(t *testing.T, want string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "app")
		err := r.Clone(WithSubmodules(context.Background(), ""), s.url+"/app.git", "main", dir)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(err)
		}
	}
	lib := s.push("lib", map[string]string{"a": strings.Repeat("a", 4096)})
	t.Run("count", func(t *testing.T) {
		var links []gitlink
		for i := range maxModules + 1 {
			links = append(links, gitlink{fmt.Sprintf("m%03d", i), lib, "../lib.git"})
		}
		s.push("app", nil, links...)
		clone(t, "more than 50")
	})
	t.Run("depth", func(t *testing.T) {
		at := lib
		for i := range maxModuleDepth {
			next := fmt.Sprintf("d%d", i)
			from := "lib"
			if i > 0 {
				from = fmt.Sprintf("d%d", i-1)
			}
			at = s.push(next, nil, gitlink{"in", at, "../" + from + ".git"})
		}
		s.push("app", nil, gitlink{"x", at, fmt.Sprintf("../d%d.git", maxModuleDepth-1)})
		clone(t, "deep")
	})
	s.push("app", nil, gitlink{"lib", lib, "../lib.git"})
	t.Run("size", func(t *testing.T) {
		defer func(n int64) { maxModuleBytes = n }(maxModuleBytes)
		maxModuleBytes = 4000
		clone(t, "too large")
	})
	t.Run("time", func(t *testing.T) {
		defer func(d time.Duration) { maxModuleTime = d }(maxModuleTime)
		maxModuleTime = time.Nanosecond
		clone(t, "too long")
	})
	t.Run("list", func(t *testing.T) {
		s.push("app", map[string]string{".gitmodules": strings.Repeat("# long\n", maxGitmodules/7+1)}, gitlink{"lib", lib, ""})
		clone(t, "too large")
	})
}

// A stack's copy takes the submodules its repository fetched, or says which one
// is missing and stays as it is.
func TestCopyTakesSubmodules(t *testing.T) {
	s := newSite(t)
	r := fetching(t)
	lib := s.push("lib", map[string]string{"a": "a1"})
	s.push("app", map[string]string{"web/compose.pkl": "1", "db/compose.pkl": "1"}, gitlink{"web/lib", lib, "../lib.git"})
	root := t.TempDir()
	source, web, db := filepath.Join(root, "source"), filepath.Join(root, "web"), filepath.Join(root, "db")
	each := WithEachSubmodule(context.Background(), false)
	ctx := context.Background()
	if err := r.Clone(each, s.url+"/app.git", "main", source); err != nil {
		t.Fatal(err)
	}
	for folder, dest := range map[string]string{"web": web, "db": db} {
		if err := r.CopyFolder(ctx, source, dest, "../source", "main", folder, "compose.pkl"); err != nil {
			t.Fatal(err)
		}
	}
	if got := tracked(t, r, web, "web"); !slices.Equal(got, []string{"compose.pkl", "lib/a"}) || r.Unfetched(ctx, web, "web") != nil {
		t.Fatal(got)
	}

	same := func(want bool) {
		t.Helper()
		if got, err := r.SameTracked(ctx, web, "web", source, "web"); err != nil || got != want {
			t.Fatalf("same %v, want %v: %v", got, want, err)
		}
	}
	same(true)

	// What the commit does not hold so is named, in a submodule too.
	extra := func(want string) {
		t.Helper()
		if got, err := r.Extra(ctx, web); err != nil || got != want {
			t.Fatalf("%q, want %q: %v", got, want, err)
		}
	}
	extra("")
	for _, name := range []string{"web/lib/data", "web/data"} {
		put(t, filepath.Join(web, name), "a container's")
		extra(name)
		if err := os.Remove(filepath.Join(web, name)); err != nil {
			t.Fatal(err)
		}
	}
	put(t, filepath.Join(web, "web/lib/a"), "edited")
	extra("web/lib/a")
	put(t, filepath.Join(web, "web/lib/a"), "a1")

	lib2 := s.push("lib", map[string]string{"a": "a2"})
	s.push("app", map[string]string{"web/compose.pkl": "2", "db/compose.pkl": "2"}, gitlink{"web/lib", lib2, "../lib.git"})
	pull := func(ctx context.Context, dir string) bool {
		t.Helper()
		changed, err := r.Pull(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if !pull(each, source) {
		t.Fatal("the repository did not follow")
	}
	same(false)
	if !r.FolderChanged(ctx, source, web) || !pull(ctx, web) || read(t, filepath.Join(web, "web/lib/a")) != "a2" {
		t.Fatal("the copy did not follow")
	}
	if r.FolderChanged(ctx, source, web) || pull(ctx, web) {
		t.Fatal("a copy that is up to date changed")
	}

	// The repository moves on, and only the stack that needs it stays.
	s.push("app", map[string]string{"web/compose.pkl": "3", "db/compose.pkl": "3"}, gitlink{"web/lib", strings.Repeat("2", 40), "../lib.git"})
	pull(each, source)
	var module *SubmoduleError
	if _, err := r.Pull(ctx, web); !errors.As(err, &module) || module.Path != "web/lib" || read(t, filepath.Join(web, "web/compose.pkl")) != "2" || read(t, filepath.Join(web, "web/lib/a")) != "a2" {
		t.Fatal(err)
	}
	if !pull(ctx, db) || read(t, filepath.Join(db, "db/compose.pkl")) != "3" {
		t.Fatal("a stack without submodules waits for one")
	}
	if err := r.Unfetched(ctx, web, "web"); err != nil {
		t.Fatal("the files it has are whole", err)
	}

	// It is asked for at once the first time, and after that ever less.
	list, err := r.Submodules(source, "")
	if err != nil || len(list) != 1 || list[0].Error == "" {
		t.Fatal(list, err)
	}
	asked := func(ctx context.Context, since time.Duration) bool {
		t.Helper()
		list[0].Since = time.Now().Add(-since)
		list[0].Tried = time.Now().Add(-time.Minute)
		if err := saveModules(source, list); err != nil {
			t.Fatal(err)
		}
		before := s.asks("lib")
		pull(ctx, source)
		return s.asks("lib") > before
	}
	if !asked(each, 90*time.Second) || asked(each, time.Hour) || !asked(WithEachSubmodule(context.Background(), true), time.Hour) {
		t.Fatal("the wait after a failure is wrong")
	}
}
