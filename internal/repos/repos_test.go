package repos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const recipe = "amends \"package://pkg.ushd.ca/dill@0.35.0#/dill.pkl\"\n\nconfig { name = \"web\" }\n"

type rig struct {
	t      *testing.T
	origin string
	data   string
	stacks *store.FSStore
	s      *Service
}

func (r *rig) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.origin
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r *rig) commit(files map[string]string) {
	r.t.Helper()
	for name, content := range files {
		full := filepath.Join(r.origin, name)
		if content == "" {
			if err := os.RemoveAll(full); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-qm", "change")
}

func newRig(t *testing.T, files map[string]string) *rig {
	t.Helper()
	r := &rig{t: t, origin: filepath.Join(t.TempDir(), "homelab"), data: t.TempDir()}
	if err := os.Mkdir(r.origin, 0o700); err != nil {
		t.Fatal(err)
	}
	r.git("init", "-q", "-b", "main")
	r.commit(files)
	var err error
	if r.stacks, err = testutil.NewFSStore(r.data); err != nil {
		t.Fatal(err)
	}
	r.s = New(r.data, r.stacks, gitpkg.New(), nil, func(context.Context, store.StackID) (func(), error) { return func() {}, nil })
	return r
}

func (r *rig) connect() Repository {
	r.t.Helper()
	repo, err := r.s.Connect(context.Background(), Spec{URL: "file://" + r.origin})
	if err != nil {
		r.t.Fatal(err)
	}
	return repo
}

func (r *rig) sync(id string) []string {
	r.t.Helper()
	moved, err := r.s.Sync(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return ids(moved)
}

// ids are the IDs as words, which in these tests are the stacks' names.
func ids(stacks []store.StackID) (out []string) {
	for _, id := range stacks {
		out = append(out, string(id))
	}
	return out
}

func (r *rig) read(stack, file string) string {
	r.t.Helper()
	got, err := r.stacks.ReadFile(store.StackID(stack), file)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) states(id string) map[string]string {
	r.t.Helper()
	repo, err := r.s.Get(id)
	if err != nil {
		r.t.Fatal(err)
	}
	rows, err := r.s.Rows(repo, func(st *store.Stack) string { return st.Name })
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		out[row.Path] = row.State
	}
	return out
}

func TestSearchListsOnlyRecipes(t *testing.T) {
	r := newRig(t, map[string]string{
		"apps/web/compose.pkl": recipe,
		"apps/db/main.pkl":     "// a local schema\namends \"../dill.pkl\"\n",
		"apps/other/main.pkl":  "amends \"pkl:Project\"\n",
		"apps/note/main.pkl":   "// amends \"dill.pkl\"\n",
		"apps/big/main.pkl":    recipe + strings.Repeat("/", maxRecipeSize),
		"apps/web/extra.pkl":   recipe,
	})
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "compose.pkl"), []byte(recipe), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.origin, "apps", "folder-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.origin, "apps", "file-link"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "compose.pkl"), filepath.Join(r.origin, "apps", "file-link", "compose.pkl")); err != nil {
		t.Fatal(err)
	}
	r.git("add", "-A")
	r.git("commit", "-qm", "links")

	repo := r.connect()
	want := []Folder{{"apps/db", "main.pkl"}, {"apps/web", "compose.pkl"}}
	if repo.ID != "homelab" || !slices.Equal(repo.Found, want) || repo.Partial == "" {
		t.Fatalf("got %q %v %q", repo.ID, repo.Found, repo.Partial)
	}
	for _, folder := range []string{"apps/folder-link", "nothing"} {
		var field *FieldError
		if _, err := r.s.Connect(context.Background(), Spec{URL: r.origin, Folder: folder}); !errors.As(err, &field) || field.Field != "folder" {
			t.Fatalf("folder %s: %v", folder, err)
		}
	}
}

func TestConnectNamesTheWrongField(t *testing.T) {
	r := newRig(t, map[string]string{"compose.pkl": recipe})
	for want, spec := range map[string]Spec{
		"url":           {},
		"branch":        {URL: r.origin, Branch: "--upload-pack=x"},
		"poll_interval": {URL: r.origin, PollInterval: "5s"},
	} {
		var field *FieldError
		if _, err := r.s.Connect(context.Background(), spec); !errors.As(err, &field) || field.Field != want {
			t.Errorf("%s: %v", want, err)
		}
	}
	_, err := r.s.Connect(context.Background(), Spec{URL: "https://user:secret@example.invalid/x.git"})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("password in address: %v", err)
	}
	if list, err := r.s.List(); err != nil || len(list) != 0 {
		t.Fatalf("something was stored: %v %v", list, err)
	}
}

// A recipe may reach Dill's schema through templates of the repository.
func TestSearchFollowsTemplates(t *testing.T) {
	template := "open module web\nextends \"dill:schema\"\n"
	amends := func(target string) string { return "amends \"" + target + "\"\nname = \"web\"\n" }
	files := map[string]string{
		"shared/web.pkl":       template,
		"shared/more/main.pkl": "open module more extends \"../web.pkl\"\n",
		"shared/loop.pkl":      amends("loop.pkl"),
		"apps/one/compose.pkl": amends("../../shared/web.pkl"),
		"apps/two/compose.pkl": amends("../../shared/more/main.pkl"),
		"apps/out/compose.pkl": amends("../../../dill.pkl.d/web.pkl"),
		"apps/top/compose.pkl": amends("/shared/web.pkl"),
		"apps/gone/main.pkl":   amends("../nothing.pkl"),
		"apps/loop/main.pkl":   amends("../../shared/loop.pkl"),
		"apps/link/main.pkl":   amends("../../shared/link.pkl"),
		"apps/dir/main.pkl":    amends("../../linked/web.pkl"),
		"apps/long/main.pkl":   amends("../../chain/1.pkl"),
	}
	for i := 1; i <= 9; i++ {
		files[fmt.Sprintf("chain/%d.pkl", i)] = fmt.Sprintf("open module c\nextends \"%d.pkl\"\n", i+1)
	}
	files["chain/10.pkl"] = template
	r := newRig(t, files)
	for link, to := range map[string]string{"shared/link.pkl": "web.pkl", "linked": "shared"} {
		if err := os.Symlink(to, filepath.Join(r.origin, link)); err != nil {
			t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-qm", "links")

	want := []Folder{{"apps/one", "compose.pkl"}, {"apps/two", "compose.pkl"}}
	if found := r.connect().Found; !slices.Equal(found, want) {
		t.Fatalf("got %v", found)
	}
}

func TestOnlyAChangedFolderMoves(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe, "db/compose.pkl": recipe, "README.md": "one"})
	id := r.connect().ID
	for _, name := range []string{"web", "db"} {
		if _, err := r.s.Add(context.Background(), id, name, name, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	st, err := r.stacks.Get("web")
	if err != nil || !st.Git.ReadOnly || st.Git.AutoDeploy || st.Git.Repository != id || st.Git.Folder != "web" {
		t.Fatalf("%+v %v", st.Git, err)
	}
	repo, _ := r.stacks.RepoDir("web")
	if _, err := os.Stat(filepath.Join(repo, "db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the copy holds another stack's folder")
	}
	first, _ := gitpkg.New().ShortRef(context.Background(), repo)

	r.commit(map[string]string{"README.md": "two"})
	if moved := r.sync(id); len(moved) != 0 {
		t.Fatalf("moved %v for a file outside every folder", moved)
	}
	if now, _ := gitpkg.New().ShortRef(context.Background(), repo); now != first {
		t.Fatal("the revision changed without the folder")
	}

	r.commit(map[string]string{"web/compose.pkl": recipe + "// new\n"})
	if moved := r.sync(id); !slices.Equal(moved, []string{"web"}) {
		t.Fatalf("moved %v", moved)
	}
	if !strings.Contains(r.read("web", "compose.pkl"), "// new") {
		t.Fatal("the new file is not there")
	}

	r.commit(map[string]string{"web": "", "added/main.pkl": recipe})
	if moved := r.sync(id); len(moved) != 0 {
		t.Fatalf("moved %v", moved)
	}
	st, _ = r.stacks.Get("web")
	if st.Git.SyncError != gitpkg.ErrFolderGone.Error() || !strings.Contains(r.read("web", "compose.pkl"), "// new") {
		t.Fatalf("gone folder: %q", st.Git.SyncError)
	}
	if got := r.states(id); got["web"] != Gone || got["db"] != Added || got["added"] != NotAdded {
		t.Fatal(got)
	}
	// It comes back: the mark goes.
	r.commit(map[string]string{"web/compose.pkl": recipe})
	r.sync(id)
	if st, _ = r.stacks.Get("web"); st.Git.SyncError != "" {
		t.Fatal(st.Git.SyncError)
	}
}

func TestRewrittenHistoryWaits(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe})
	id := r.connect().ID
	if _, err := r.s.Add(context.Background(), id, "web", "web", "", ""); err != nil {
		t.Fatal(err)
	}
	st, _ := r.stacks.Get("web")
	src := *st.Git
	src.AutoDeploy = true
	if err := r.stacks.UpdateGitSource("web", &src); err != nil {
		t.Fatal(err)
	}
	src.Folder = "elsewhere"
	if err := r.stacks.UpdateGitSource("web", &src); !errors.Is(err, store.ErrRepositorySource) {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(r.origin, "web", "compose.pkl"), []byte(recipe+"// rewritten\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--amend", "-m", "again")
	if _, err := r.s.Sync(context.Background(), id); !errors.Is(err, gitpkg.ErrDiverged) {
		t.Fatal(err)
	}
	if repo, _ := r.s.Get(id); !repo.Rewritten || strings.Contains(r.read("web", "compose.pkl"), "rewritten") {
		t.Fatalf("%+v", repo)
	}
	// While the remote does not answer nothing is taken, so the stack goes on
	// deploying by itself.
	if err := os.Rename(r.origin, r.origin+".away"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.UseRemote(context.Background(), id); err == nil {
		t.Fatal("a remote that is away was taken")
	}
	if st, _ := r.stacks.Get("web"); !st.Git.AutoDeploy {
		t.Error("auto-deploy was turned off though nothing was taken")
	}
	if err := os.Rename(r.origin+".away", r.origin); err != nil {
		t.Fatal(err)
	}
	if err := r.s.UseRemote(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	r.sync(id)
	st, _ = r.stacks.Get("web")
	if st.Git.AutoDeploy || !strings.Contains(r.read("web", "compose.pkl"), "rewritten") {
		t.Fatalf("%+v", st.Git)
	}
}

// A repository whose sync hangs does not hold up the others.
func TestAHungSyncDoesNotDelayTheOthers(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, name := range []string{"first", "second"} { // of the same remote, in this order
		if _, err := r.s.Add(ctx, r.connect().ID, "web", name, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	r.commit(map[string]string{"web/compose.pkl": recipe + "// changed\n"})
	r.s.lock = func(ctx context.Context, name store.StackID) (func(), error) {
		if name == "first" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return func() {}, nil
	}
	var got string
	r.s.Run(ctx, func(stack store.StackID) { got = string(stack); cancel() })
	if got != "second" {
		t.Errorf("moved %q while the first repository hung", got)
	}
}

func TestLookInFolderGoesAway(t *testing.T) {
	r := newRig(t, map[string]string{"apps/web/compose.pkl": recipe, "README.md": "x"})
	repo, err := r.s.Connect(context.Background(), Spec{URL: "file://" + r.origin, Folder: "apps"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Add(context.Background(), repo.ID, "apps/web", "web", "", ""); err != nil {
		t.Fatal(err)
	}
	r.commit(map[string]string{"apps": ""})
	r.sync(repo.ID)
	if st, _ := r.stacks.Get("web"); st.Git.SyncError != gitpkg.ErrFolderGone.Error() {
		t.Fatal(st.Git.SyncError)
	}
}

func TestAddAndRemoveRefusals(t *testing.T) {
	r := newRig(t, map[string]string{"web/compose.pkl": recipe})
	id := r.connect().ID
	ctx := context.Background()
	for field, args := range map[string][2]string{"name": {"web", "Bad Name"}, "folder": {"../x", "web"}} {
		var wrong *FieldError
		if _, err := r.s.Add(ctx, id, args[0], args[1], "", ""); !errors.As(err, &wrong) || wrong.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := r.s.Add(ctx, id, "web", "bridge", "", ""); err == nil || !strings.Contains(err.Error(), "a network of their own") {
		t.Error("an engine's name:", err)
	}
	st, err := r.s.Add(ctx, id, "web", "web", "host1", "")
	if err != nil || st.Host != "host1" {
		t.Fatal(st, err)
	}
	if _, err := r.s.Add(ctx, id, "web", "web", "", ""); err == nil {
		t.Fatal("a second stack of the name was added")
	}
	if err := r.s.Remove(id); !errors.Is(err, ErrInUse) {
		t.Fatal(err)
	}
	// Metadata that cannot be read may be a user of the repository.
	if err := os.WriteFile(filepath.Join(r.data, "stacks", "web", "meta.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Remove(id); !errors.Is(err, ErrUnknownUse) {
		t.Fatal(err)
	}
	if err := r.stacks.DeleteUnreadable("web"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Remove(id); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{id, "..", "no"} {
		if _, err := r.s.Get(bad); !errors.Is(err, ErrNotFound) {
			t.Fatal(bad, err)
		}
	}
}

func TestSwitch(t *testing.T) {
	r := newRig(t, map[string]string{"web/main.pkl": recipe + "// from git\n", "web/conf/app.conf": "a=1\n"})
	id := r.connect().ID
	ctx := context.Background()
	if _, err := r.stacks.Create("web", recipe); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"missing", "web"}, {"web", "nothing"}} {
		if _, err := r.s.Compare(ctx, id, store.StackID(bad[0]), bad[1]); err == nil {
			t.Fatal(bad)
		}
	}
	c, err := r.s.Compare(ctx, id, "web", "web")
	if err != nil || c.EntryIncoming != "main.pkl" || len(c.Current) != 1 || len(c.Candidate) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
	if err := r.stacks.WriteFile("web", "compose.pkl", recipe+"// edited\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Switch(ctx, id, "web", "web", c.Token); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	old, _ := r.stacks.Get("web")
	if old.Git != nil {
		t.Fatal("switched on a stale review")
	}
	r.s.versions = history.Open(ctx, r.data, r.stacks, gitpkg.New())
	c, _ = r.s.Compare(ctx, id, "web", "web")
	if err := r.s.Switch(ctx, id, "web", "web", c.Token); err != nil {
		t.Fatal(err)
	}
	// What the stack was is its last version.
	if _, files, err := r.s.versions.Read(ctx, old, 1); err != nil || !strings.Contains(string(files["compose.pkl"].Content), "edited") {
		t.Fatal(files, err)
	}
	st, err := r.stacks.Get("web")
	if err != nil || st.Git.Repository != id || st.Entrypoint != "main.pkl" || !strings.Contains(r.read("web", "main.pkl"), "from git") {
		t.Fatalf("%+v %v", st, err)
	}
	kept, err := os.ReadFile(filepath.Join(r.data, "stacks", "web", "compose.pkl"))
	if err != nil || !strings.Contains(string(kept), "edited") {
		t.Fatal("the workspace's files are gone", err)
	}
	if _, err := r.s.Compare(ctx, id, "web", "web"); err == nil {
		t.Fatal("a Git stack was offered a switch")
	}
	if held, err := r.stacks.AgentUnseen("web"); err != nil || held {
		t.Fatal("a person's stack is held as an agent's", err)
	}

	// One that is held for an agent's source stays so: nobody has applied it.
	if _, err := r.stacks.CreateAgentFiles("", "drafted", "compose.pkl", map[string]string{"compose.pkl": recipe}); err != nil {
		t.Fatal(err)
	}
	if c, err = r.s.Compare(ctx, id, "drafted", "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Switch(ctx, id, "drafted", "web", c.Token); err != nil {
		t.Fatal(err)
	}
	if held, err := r.stacks.AgentUnseen("drafted"); err != nil || !held {
		t.Fatal("the switch ended the hold", err)
	}
}

func TestBackoff(t *testing.T) {
	for failures, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour, time.Hour} {
		if got := wait(5*time.Minute, failures); got != want {
			t.Errorf("%d: %v", failures, got)
		}
	}
	if got := wait(2*time.Hour, 3); got != 2*time.Hour {
		t.Error(got)
	}
}
