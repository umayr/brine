package deploys

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Two stacks of one repository that import a file beside their folders.
const (
	sharedWeb = `import "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"

function app(name: String, port: Int, inside: Int): dill.Service = new {
  image = name
  ports { ["web"] { target = inside; published = port } }
  environment { ["TZ"] = "America/Toronto" }
}
`
	blog = `amends "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"
import "../shared/web.pkl"

name = "blog"
engine = "docker"
services {
  ["web"] = (web.app("ghost:6", 8080, 2368)) {
    environment { ["url"] = "https://blog.example.com" }
  }
}
`
	alone = `amends "package://pkg.ushd.ca/dill@0.45.0#/dill.pkl"
name = "alone"; engine = "docker"; services { ["web"] { image = "busybox"; restart = "no" } }
`
)

// repoRig is a rig with a connected repository of the given files.
type repoRig struct {
	*rig
	repos  *repos.Service
	dill   *dill.Runner
	id     string
	commit func(files map[string]string)
}

func newRepoRig(t *testing.T, files map[string]string) *repoRig {
	t.Helper()
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	origin := filepath.Join(t.TempDir(), "homelab")
	testutil.OK(t, os.Mkdir(origin, 0o700))
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = origin
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	r := &repoRig{dill: dill.New()}
	r.dill.InProcess = &host.ValidateOptions{PklPath: pkl}
	r.dill.ResolveStack = func(recipe string) (store.StackID, string, error) {
		stacks, err := r.stacks.List()
		for _, st := range stacks {
			if st.PklPath == recipe {
				return st.ID, st.Name, nil
			}
		}
		return "", "", errors.Join(err, errors.New("no stack has this recipe"))
	}
	r.commit = func(files map[string]string) {
		t.Helper()
		for name, text := range files {
			name = filepath.Join(origin, name)
			testutil.OK(t, errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o600)))
		}
		git("add", "-A")
		git("commit", "-qm", "change")
	}
	git("init", "-q", "-b", "main")
	testutil.OK(t, os.Symlink("../secret.txt", filepath.Join(origin, "link.pkl")))
	r.commit(files)
	r.rig = newRig(t, func(d *Deps) {
		d.Dill = r.dill
		web, err := d.Stacks.RepoDir("web") // <data>/stacks/web/repo
		testutil.OK(t, err)
		r.repos = repos.New(filepath.Join(web, "../../.."), d.Stacks, d.Git, nil, func(context.Context, store.StackID) (func(), error) { return func() {}, nil })
		d.Repos = r.repos
	})
	repo, err := r.repos.Connect(t.Context(), repos.Spec{URL: "file://" + origin})
	testutil.OK(t, err)
	r.id = repo.ID
	var found []string
	for _, folder := range repo.Found {
		found = append(found, folder.Path)
		_, err := r.repos.Add(t.Context(), r.id, folder.Path, folder.Path, "", "")
		testutil.OK(t, err)
	}
	if want := []string{"alone", "blog", "wiki"}; !slices.Equal(found, want) {
		t.Fatalf("found %v, want %v", found, want)
	}
	return r
}

// sync fetches and returns the stacks that changed.
func (r *repoRig) sync(t *testing.T) []string {
	t.Helper()
	moved, err := r.repos.Sync(t.Context(), r.id)
	testutil.OK(t, err)
	var out []string
	for _, id := range moved {
		out = append(out, string(id))
	}
	slices.Sort(out)
	return out
}

// changed is what the pages say of each stack: the ones whose source differs
// from their last deploy, and those of which that is unknown.
func (r *repoRig) changed(t *testing.T) (differs, unknown []string) {
	t.Helper()
	for _, name := range []string{"alone", "blog", "wiki"} {
		st, err := r.stacks.Get(store.StackID(name))
		testutil.OK(t, err)
		if r.Undeployed(st) {
			differs = append(differs, name)
		}
		if r.SourceUnknown(st) {
			unknown = append(unknown, name)
		}
	}
	return differs, unknown
}

// archive is what a deploy of the stack sends: its files, and the folder it names.
func (r *repoRig) archive(t *testing.T, name string) (files []string, folder string, err error) {
	t.Helper()
	st, err := r.stacks.Get(store.StackID(name))
	testutil.OK(t, err)
	src, err := r.Source(t.Context(), st, nil)
	testutil.OK(t, err)
	archive, err := src.Archive()
	if err != nil {
		return nil, "", err
	}
	defer archive.Close()
	for entries := tar.NewReader(archive); ; {
		h, err := entries.Next()
		if err == io.EOF {
			return files, folder, nil
		}
		testutil.OK(t, err)
		if h.Typeflag == tar.TypeXGlobalHeader {
			folder = h.PAXRecords[agentapi.ArchiveFolder]
		} else if h.Typeflag != tar.TypeDir {
			files = append(files, h.Name)
		}
	}
}

func TestStacksShareAFileOfTheirRepository(t *testing.T) {
	wiki := strings.NewReplacer("blog", "wiki", "8080", "8081").Replace(blog)
	r := newRepoRig(t, map[string]string{
		"shared/web.pkl": sharedWeb, "shared/main.pkl": sharedWeb, "secret.txt": "not theirs", ".gitattributes": "",
		"blog/compose.pkl": blog, "blog/ghost.conf": "own", "wiki/compose.pkl": wiki, "alone/compose.pkl": alone,
	})

	if files, folder, err := r.archive(t, "blog"); err != nil || folder != "blog" || !slices.Equal(files, []string{"shared/web.pkl", "blog/compose.pkl", "blog/ghost.conf"}) {
		t.Fatal(files, folder, err)
	}
	if files, folder, err := r.archive(t, "alone"); err != nil || folder != "" || !slices.Equal(files, []string{"compose.pkl"}) {
		t.Fatal(files, folder, err)
	}
	deployAll := func() {
		t.Helper()
		for _, name := range []string{"alone", "blog", "wiki"} {
			st, err := r.stacks.Get(store.StackID(name))
			testutil.OK(t, errors.Join(err, r.dill.Validate(t.Context(), st.PklPath)))
			if out, err := r.Run(t.Context(), store.StackID(name), "admin", hostdeploy.ActionUp, "", nil); err != nil || !out.Record.Succeeded() {
				t.Fatal(name, out.Record, err)
			}
		}
		if differs, unknown := r.changed(t); differs != nil || unknown != nil {
			t.Fatal("after a deploy:", differs, unknown)
		}
	}
	deployAll()

	both := []string{"blog", "wiki"}
	r.commit(map[string]string{"shared/web.pkl": strings.Replace(sharedWeb, "Toronto", "Halifax", 1)})
	if moved := r.sync(t); !slices.Equal(moved, both) {
		t.Fatal("a shared file changed:", moved)
	}
	if differs, unknown := r.changed(t); !slices.Equal(differs, both) || unknown != nil {
		t.Fatal("a shared file changed:", differs, unknown)
	}
	deployAll()

	// Files that no recipe imports.
	r.commit(map[string]string{"shared/other.pkl": "x = 1\n", "shared/main.pkl": "y = 1\n", "secret.txt": "new"})
	if moved := r.sync(t); len(moved) != 0 {
		t.Fatal("no stack's file changed:", moved)
	}

	// What it imports cannot be listed, so it is never called unchanged.
	r.commit(map[string]string{"blog/compose.pkl": strings.Replace(blog, "web.pkl", "gone.pkl", 1)})
	if moved := r.sync(t); !slices.Equal(moved, []string{"blog"}) {
		t.Fatal(moved)
	}
	if differs, unknown := r.changed(t); differs != nil || !slices.Equal(unknown, []string{"blog"}) {
		t.Fatal(differs, unknown)
	}
	r.commit(map[string]string{"secret.txt": "newer"})
	if moved := r.sync(t); !slices.Equal(moved, []string{"blog"}) {
		t.Fatal("its imports are unknown:", moved)
	}

	// A file added later can match a pattern.
	r.commit(map[string]string{"blog/compose.pkl": blog + "local all = import*(\"../shared/*.pkl\")\n"})
	r.sync(t)
	r.commit(map[string]string{"shared/more.pkl": "z = 1\n"})
	if moved := r.sync(t); !slices.Equal(moved, []string{"blog"}) {
		t.Fatal("a pattern has a new match:", moved)
	}
}

func TestOnlyModulesOfTheRepositoryAreInReach(t *testing.T) {
	files := map[string]string{"shared/web.pkl": sharedWeb, "secret.txt": "not theirs", "blog/compose.pkl": blog, "alone/compose.pkl": alone,
		"wiki/compose.pkl": strings.ReplaceAll(blog, "blog", "wiki"), "wiki/data.json": `{"token":"not theirs"}`}
	r := newRepoRig(t, files)
	// It is in the checkout, and not in the repository.
	repo, err := r.stacks.RepoDir("blog")
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(filepath.Join(repo, "untracked.pkl"), []byte("x = 1\n"), 0o600))
	const tracked, folder = "that Git tracks in its own repository", "copy this file into the folder and read it from there"
	for what, c := range map[string]struct{ line, says string }{
		"a file that is not Pkl":  {`local x = read("../secret.txt").text`, folder},
		"a file of another stack": {`local x = read("../wiki/data.json").text`, folder},
		"a module that is read":   {`local x = read("../shared/web.pkl").text`, folder},
		".git":                    {`local x = read("../.git/config").text`, folder},
		"an untracked file":       {`import "../untracked.pkl" as x`, tracked},
		"a module of .git":        {`import "../.git/x.pkl" as x`, tracked},
		"a link":                  {`import "../link.pkl" as x`, tracked},
		"above the repository":    {`import "../../x.pkl" as x`, "outside its stack's folder"},
		"an absolute path":        {`import "file:///etc/x.pkl" as x`, "outside its stack's folder"},
	} {
		text := strings.Replace(blog, "\n\nname = ", "\n"+c.line+"\n\nname = ", 1)
		text = strings.Replace(text, `"https://blog.example.com"`, `"\(x)"`, 1)
		st, err := r.stacks.Get("blog")
		testutil.OK(t, err)
		if err := r.dill.ValidateContent(t.Context(), st.PklPath, text); err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "not theirs") {
			t.Errorf("%s: %v", what, err)
		}
	}

	// A stack that is not from Git keeps to its folder.
	testutil.Create(t, r.stacks, "plain", strings.Replace(blog, "../shared/web.pkl", "../blog/repo/shared/web.pkl", 1))
	st, err := r.stacks.Get("plain")
	testutil.OK(t, err)
	if err := r.dill.Validate(t.Context(), st.PklPath); err == nil || !strings.Contains(err.Error(), "outside its stack's folder") {
		t.Error("workspace:", err)
	}
}
