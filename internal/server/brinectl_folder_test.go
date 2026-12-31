//go:build linux || darwin

package server

import (
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

// developer is a person whose git is set up: a name, no signing, and a helper of
// their own, which must never be handed Brine's token.
func developer(t *testing.T, url, token string) *person {
	t.Helper()
	p, _ := loggedIn(t, url, token)
	testutil.OK(t, os.WriteFile(filepath.Join(p.home, ".gitconfig"), []byte(`[user]
	name = a
	email = a@example.com
[commit]
	gpgsign = false
[credential]
	helper = "!f() { cat >> \"$HOME/handed\"; }; f"
`), 0o600))
	return p
}

func (p *person) git(dir string, args ...string) string {
	p.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(p.environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (p *person) write(name, content string) {
	p.t.Helper()
	path := filepath.Join(p.dir, name)
	testutil.OK(p.t, os.MkdirAll(filepath.Dir(path), 0o700))
	testutil.OK(p.t, os.WriteFile(path, []byte(content), 0o600))
}

// keptNothing checks that the token is in no file below folder, and that the
// person's own helper was handed nothing.
func (p *person) keptNothing(folder, token string) {
	p.t.Helper()
	testutil.OK(p.t, filepath.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), token) {
			p.t.Error("the token is in", path)
		}
		return err
	}))
	if handed, err := os.ReadFile(filepath.Join(p.home, "handed")); err == nil {
		p.t.Errorf("the person's own helper was handed: %d bytes", len(handed))
	}
}

// words checks that out says each of want, whatever the width of its columns.
func words(t *testing.T, out string, want ...string) {
	t.Helper()
	squeeze := func(s string) string { return padding.ReplaceAllString(s, " ") }
	for _, w := range want {
		if !strings.Contains(squeeze(out), squeeze(w)) {
			t.Errorf("no %q in: %s", w, out)
		}
	}
}

var padding = regexp.MustCompile(" {2,}")

func TestBrinectlFromAFolder(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	f.stack("shop", "// one\n")
	testutil.Create(t, f.s.Stacks, "unkept", "// none\n") // no version yet
	testutil.Write(t, filepath.Join(testutil.Repo(t, f.s.Stacks, "fromgit"), "compose.pkl"), "// from a repository\n")
	_, err := f.s.Stacks.CreateFromGit("fromgit", "", "fromgit", &store.GitSource{URL: "https://example.com/repo.git", Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	p := developer(t, f.url, f.ownerToken)
	root := filepath.Join(t.TempDir(), "my stacks' folder")
	app, shop := filepath.Join(root, "local", "app"), filepath.Join(root, "local", "shop")

	// Clone: every workspace stack, and one that cannot be does not stop the
	// others.
	p.run(2, "clone")
	out := p.run(1, "clone", root)
	words(t, out, "local/app      cloned", "local/shop     cloned", "local/fromgit  left out: its files come from a Git repository", "local/unkept   failed: No version of this stack's files is kept yet")
	testutil.OK(t, f.s.Stacks.Delete("unkept"))
	p.keptNothing(root, f.ownerToken)
	words(t, read(t, filepath.Join(app, ".git", "config")), `[credential "`+f.url+`"]`, "git-credential")
	// git run by hand asks brinectl, and no other helper.
	p.git(app, "pull", "--ff-only")
	p.keptNothing(root, f.ownerToken)

	// Again, from the folder itself: brought forward, whatever Finder left there.
	testutil.Write(t, filepath.Join(shop, ".DS_Store"), "Finder")
	f.save("local/shop", "// two\n")
	p.dir = root
	words(t, p.run(0, "clone"), "local/app      up to date", "local/shop     updated")
	if got := read(t, filepath.Join(shop, "compose.pkl")); got != "// two\n" {
		t.Fatalf("shop is %q", got)
	}

	// Nothing to push: plan and apply.
	p.dir = app
	applies := f.host.Applies
	words(t, p.run(0, "deploy", "--yes"), "create container web-app", "local/app: deploy succeeded")

	f.host.Verb = "none"
	words(t, p.run(0, "deploy", "--yes"), "local/app: nothing to change.")
	f.host.Verb = ""

	// What is here and not committed is compared, and nothing that Git ignores.
	p.write("compose.pkl", recipe("nginx:2"))
	p.write("new.conf", "a\nb\n")
	// A stack keeps no .gitignore, whose name begins with a dot.
	p.write(".git/info/exclude", "*.local\n")
	p.write("mine.local", "ignored\n")
	saved := f.files()
	out = p.run(0, "diff")
	words(t, out, "compose.pkl", "+1 −1", "new.conf", "added +2 −0", "What a deploy changes:", "recreate container app-web, restarts web", "Not known:")
	if strings.Contains(out, "mine.local") {
		t.Error("an ignored file was sent")
	}
	words(t, p.run(0, "diff", "local/app", "--json"), `"differs_from_saved": true`)
	p.run(2, "diff", "local/shop")

	// Without a terminal it is refused before anything is committed.
	head := p.git(app, "rev-parse", "HEAD")
	words(t, p.run(3, "deploy", "-m", "two"), "add --yes")
	words(t, p.run(3, "deploy", "--yes"), "uncommitted changes")
	words(t, p.run(2, "deploy", "local/shop", "-m", "two", "--yes"), "not the folder of local/shop")
	if p.git(app, "rev-parse", "HEAD") != head || f.host.Applies != applies+1 {
		t.Fatal("something was done")
	}

	// A commit that fails: nothing else happens.
	hook := filepath.Join(app, ".git", "hooks", "pre-commit")
	testutil.OK(t, os.WriteFile(hook, []byte("#!/bin/sh\necho no thanks\nexit 1\n"), 0o700))
	words(t, p.run(1, "deploy", "-m", "two", "--yes"), "no thanks", "the commit failed. Nothing was pushed or deployed")
	testutil.OK(t, os.Remove(hook))
	if f.files()["compose.pkl"] != saved["compose.pkl"] || f.host.Applies != applies+1 {
		t.Fatal("something was done")
	}

	// "No" after the push: saved, not deployed.
	p.terminal, p.typed = true, "n\n"
	words(t, p.run(3, "deploy", "-m", "two"), "Pushed 1 commit", "create container web-app", "Deploy? [y/N]", "not confirmed. The files are saved in Brine and nothing was deployed")
	if f.files()["compose.pkl"] != recipe("nginx:2") || f.files()["new.conf"] != "a\nb\n" || f.host.Applies != applies+1 {
		t.Fatalf("after no: %q, %d applies", f.files(), f.host.Applies-applies)
	}
	p.typed = "y\n"
	words(t, p.run(0, "deploy"), "Deploy? [y/N]", "local/app: deploy succeeded")
	p.terminal, p.typed = false, ""

	// An edit, and all of it in one.
	p.write("compose.pkl", recipe("nginx:3"))
	words(t, p.run(0, "deploy", "-m", "three", "--yes"), "Pushed 1 commit", "local/app: deploy succeeded")
	if f.files()["compose.pkl"] != recipe("nginx:3") || f.host.Applies != applies+3 {
		t.Fatalf("after deploy -m: %q, %d applies", f.files(), f.host.Applies-applies)
	}
	p.dir = root
	words(t, p.run(0, "clone"), "local/app      up to date", "local/shop     up to date")

	// Nothing to change is an exit code of its own.
	p.dir = app
	f.draft.set(func() { f.draft.answer = planOf(planned("web", "none")) })
	words(t, p.run(5, "diff"), "No file differs from the last deploy.", "local/app: nothing to change.")

	// A push that Brine does not take: its reason, and nothing planned.
	p.write("compose.pkl", "not a recipe\n")
	plans := len(f.host.PlanReqs)
	words(t, p.run(3, "deploy", "-m", "broken", "--yes"), "Brine did not take the push: the recipe has errors", "compose.pkl", "Nothing was deployed")
	if len(f.host.PlanReqs) != plans || f.files()["compose.pkl"] != recipe("nginx:3") {
		t.Fatal("something was done")
	}
	p.git(app, "reset", "--quiet", "--hard", "origin/main")

	// A push whose answer is lost may or may not have been saved.
	f.on(func(http.ResponseWriter, *http.Request) bool { panic(http.ErrAbortHandler) })
	p.write("compose.pkl", recipe("nginx:5"))
	plans = len(f.host.PlanReqs)
	words(t, p.run(4, "deploy", "-m", "lost", "--yes"), "Whether the push was saved is unknown; nothing was deployed")
	if len(f.host.PlanReqs) != plans {
		t.Fatal("planned")
	}
	f.on(nil)
	p.git(app, "reset", "--quiet", "--hard", "origin/main")

	// What a person has made is left alone and said.
	p.write("notes.conf", "mine\n")
	words(t, p.run(0, "clone", root), "local/app      left alone: uncommitted changes")
	f.save("local/app", recipe("nginx:4"))
	words(t, p.run(1, "clone", root), "local/app      left alone: uncommitted changes, so what is new in Brine was not brought in")
	p.git(app, "commit", "--quiet", "--all", "--message", "mine")
	mine := p.git(app, "rev-parse", "HEAD")
	words(t, p.run(1, "clone", root), "local/app      left alone: its history and Brine's went apart (1 commit here, 1 commit there)")
	words(t, p.run(3, "deploy", "--yes"), "Brine has a newer version of the files", "Nothing was deployed")
	if p.git(app, "rev-parse", "HEAD") != mine || read(t, filepath.Join(app, "notes.conf")) != "mine\n" {
		t.Fatal("the clone was changed")
	}
	p.git(app, "reset", "--quiet", "--hard", "origin/main")
	p.write("notes.conf", "more\n")
	p.git(app, "commit", "--quiet", "--all", "--message", "more")
	words(t, p.run(0, "clone", root), "local/app      left alone: 1 commit not pushed")

	// A folder in the way, and stacks that are gone.
	f.stack("other", "// one\n")
	testutil.OK(t, os.WriteFile(filepath.Join(root, "local", "other"), []byte("mine\n"), 0o600))
	testutil.OK(t, f.s.Stacks.Delete("shop"))
	out = p.run(1, "clone", root)
	words(t, out, "local/other    failed: in the way:", "local/shop     gone: deleted, moved or renamed", "its folder stays", "local/app      left alone")
	if read(t, filepath.Join(root, "local", "other")) != "mine\n" || read(t, filepath.Join(shop, "compose.pkl")) != "// two\n" {
		t.Fatal("a folder was changed")
	}
	// An ignored file is not overwritten by what Brine has at its name.
	testutil.OK(t, os.Remove(filepath.Join(root, "local", "other")))
	words(t, p.run(0, "clone", root), "local/other    cloned")
	otherDir := filepath.Join(root, "local", "other")
	testutil.OK(t, os.WriteFile(filepath.Join(otherDir, ".git", "info", "exclude"), []byte("extra.conf\n"), 0o600))
	testutil.OK(t, os.WriteFile(filepath.Join(otherDir, "extra.conf"), []byte("mine\n"), 0o600))
	other, err := f.s.Stacks.Get("other")
	testutil.OK(t, err)
	testutil.OK(t, f.s.Stacks.ReplaceFiles(other.ID, "compose.pkl", map[string]string{"compose.pkl": "// one\n", "extra.conf": "theirs\n"}))
	words(t, p.run(1, "clone", root), "local/other    left alone: what is new could not be brought in")
	if read(t, filepath.Join(otherDir, "extra.conf")) != "mine\n" {
		t.Fatal("an ignored file was overwritten")
	}
	p.keptNothing(root, f.ownerToken)

	// With access by Git off, once.
	testutil.OK(t, f.s.switches.Turn(switches.GitAccess, false))
	out = p.run(3, "clone", root)
	if strings.Count(out, "access with Git is off") != 1 || strings.Contains(out, "local/app") {
		t.Error(out)
	}
	words(t, out, f.url+"/settings/git")
}

func TestWhoBrinectlWorksFromAFolderFor(t *testing.T) {
	t.Parallel()
	f := newDiffFixture(t)
	f.stack("shop", "// one\n")
	rig := &proposeRig{classFixture: f.classFixture, t: t, stacks: f.s.Stacks}
	viewer := f.token(t, "viewer", auth.RoleViewer)
	deploys := rig.limited("d", auth.RightDeploy, "app")
	reads := rig.limited("r", auth.RightRead, "app")
	owner := developer(t, f.url, f.ownerToken)
	all := filepath.Join(t.TempDir(), "all")
	owner.run(0, "clone", all)

	saved := f.files()
	refused := func(p *person, token, clone string) {
		t.Helper()
		applies, plans := f.host.Applies, f.draft.planned()
		p.dir = clone
		p.write("compose.pkl", recipe("nginx:9"))
		words(t, p.run(3, "diff"), "Comparing files takes the API token, or a token of the role owner.")
		words(t, p.run(3, "deploy", "-m", "no", "--yes"), "Brine did not take the push", "may not change the files")
		if f.host.Applies != applies || f.draft.planned() != plans || f.files()["compose.pkl"] != saved["compose.pkl"] {
			t.Error("something was done")
		}
		p.git(clone, "reset", "--quiet", "--hard", "origin/main")
	}

	// A viewer reads no files.
	v := developer(t, f.url, viewer)
	root := filepath.Join(t.TempDir(), "v")
	out := v.run(3, "clone", root)
	words(t, out, "local/app    left out: this token may not read its files", "local/shop   left out: this token may not read its files")
	if _, err := os.Stat(filepath.Join(root, "local", "app", ".git")); err == nil {
		t.Error("cloned")
	}
	// In a clone that someone else made, their token does no more.
	refused(v, viewer, filepath.Join(all, "local", "app"))

	// A token limited to read is not given the files either.
	words(t, developer(t, f.url, reads).run(3, "clone", filepath.Join(t.TempDir(), "r")), "local/app    left out")

	// A limited token that deploys clones its own stack, and may deploy what is
	// saved, but neither compare nor push.
	d := developer(t, f.url, deploys)
	root = filepath.Join(t.TempDir(), "d")
	out = d.run(0, "clone", root)
	words(t, out, "local/app    cloned")
	if strings.Contains(out, "shop") {
		t.Error("told of another stack")
	}
	app := filepath.Join(root, "local", "app")
	refused(d, deploys, app)
	applies := f.host.Applies
	words(t, d.run(0, "deploy", "--yes"), "local/app: deploy succeeded")
	d.dir = t.TempDir()
	words(t, d.run(0, "deploy", "local/app", "--yes"), "local/app: deploy succeeded")
	d.run(3, "deploy", "local/shop", "--yes")
	if f.host.Applies != applies+2 {
		t.Error("applies:", f.host.Applies-applies)
	}
	d.keptNothing(root, deploys)

	// Git asks, and gets nothing for another address.
	owner.dir = filepath.Join(all, "local", "app")
	for _, other := range []string{"https://elsewhere.invalid", strings.Replace(f.url, "http://", "https://", 1), "http://127.0.0.1:1"} {
		scheme, host, _ := strings.Cut(other, "://")
		owner.typed = "protocol=" + scheme + "\nhost=" + host + "\n\n"
		if said := owner.run(0, "git-credential", "get"); said != "" {
			t.Errorf("%s was given something", other)
		}
	}
	owner.typed = "protocol=http\nhost=" + strings.TrimPrefix(f.url, "http://") + "\n\n"
	words(t, owner.run(0, "git-credential", "get"), "password="+f.ownerToken+"\n")
	for _, operation := range []string{"store", "erase"} {
		owner.typed += "password=other\n"
		if said := owner.run(0, "git-credential", operation); said != "" {
			t.Error(operation, said)
		}
	}
	owner.typed = ""
	code, _, _ := f.ask(http.MethodGet, "/api/stacks", "", map[string]string{"Authorization": "Bearer " + f.ownerToken}, nil)
	if code != http.StatusOK {
		t.Fatal(code)
	}
}

// A person whose line is to deploy a stack is a Deploy person: the level is
// enough to deploy what is saved, and not to push.
func TestBrinectlOfAPersonWhoDeploys(t *testing.T) {
	t.Parallel()
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	f, secret, lines := personPushing(t, pkl, linesFor("app"))
	lines()
	p := developer(t, f.url, secret)
	root := filepath.Join(t.TempDir(), "p")
	words(t, p.run(0, "clone", root), "local/app")
	p.dir = filepath.Join(root, "local", "app")
	saved, applies := f.files(), f.host.Applies
	p.write("compose.pkl", recipe("nginx:9"))
	words(t, p.run(3, "diff"), "Comparing files takes")
	words(t, p.run(3, "deploy", "-m", "no", "--yes"), "Brine did not take the push", "may not change the files")
	if f.host.Applies != applies || f.files()["compose.pkl"] != saved["compose.pkl"] {
		t.Fatal("something was done")
	}
	p.git(p.dir, "reset", "--quiet", "--hard", "origin/main")
	p.terminal, p.typed = true, "y\n"
	words(t, p.run(0, "deploy"), "local/app: deploy succeeded")
	if f.host.Applies != applies+1 {
		t.Fatal("applies:", f.host.Applies-applies)
	}
	p.keptNothing(root, secret)
}
