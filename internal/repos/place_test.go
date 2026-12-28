package repos

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// openRequests is what the stacks' hosts have open.
type openRequests struct {
	open, unreadable bool
	held             []string
}

func (o *openRequests) Hold(_ context.Context, stack store.StackID) (func(), error) {
	o.held = append(o.held, string(stack))
	return func() {}, nil
}

func (o *openRequests) Unresolved(store.StackID) (bool, error) {
	if o.unreadable {
		return false, errors.New("synthetic")
	}
	return o.open, nil
}

type placeRig struct {
	*rig
	id    string
	other string // another repository
	open  *openRequests
}

// newPlaceRig has the stacks web, db and old added from a repository, and
// another repository that has web changed, db as it is, no old, and new.
func newPlaceRig(t *testing.T) *placeRig {
	t.Helper()
	other := newRig(t, map[string]string{
		"stacks/web/compose.pkl": recipe + "// moved\n", "stacks/web/site.conf": "new",
		"stacks/db/compose.pkl": recipe, "stacks/new/compose.pkl": recipe,
	})
	r := newRig(t, map[string]string{
		"apps/web/compose.pkl": recipe, "apps/web/site.conf": "old",
		"apps/db/compose.pkl": recipe, "apps/old/compose.pkl": recipe,
	})
	id := r.connect().ID
	for _, name := range []string{"web", "db", "old"} {
		if _, err := r.s.Add(context.Background(), id, "apps/"+name, name, "host-1", ""); err != nil {
			t.Fatal(err)
		}
	}
	web, err := r.stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	src := *web.Git
	src.AutoDeploy = true
	if err := r.stacks.UpdateGitSource("web", &src); err != nil {
		t.Fatal(err)
	}
	p := &placeRig{rig: r, id: id, other: "file://" + other.origin, open: &openRequests{}}
	r.s.SetRequests(p.open)
	// It looked in all of the repository, and is to look in one folder.
	if err := r.s.ChangePlace(context.Background(), id, PlaceChange{Folder: new("apps")}, p.review(PlaceChange{Folder: new("apps")}).Token, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "db", "old"} {
		if held, err := r.stacks.AgentUnseen(store.StackID(name)); err != nil || held {
			t.Fatal(name, "is held for another folder to look in", err)
		}
	}
	return p
}

func (r *placeRig) change() PlaceChange {
	return PlaceChange{URL: &r.other, Folder: new("stacks"), PollInterval: new("9m")}
}

func (r *placeRig) review(c PlaceChange) *PlaceReview {
	r.t.Helper()
	review, err := r.s.ReviewPlace(context.Background(), r.id, c)
	if err != nil {
		r.t.Fatal(err)
	}
	return review
}

// files is everything below the data folder but Git's own.
func (r *placeRig) files() map[string]string {
	r.t.Helper()
	all := map[string]string{}
	err := filepath.WalkDir(r.data, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		text, err := os.ReadFile(p)
		all[strings.TrimPrefix(p, r.data)] = string(text)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return all
}

// atNew checks that all of the repository and its stacks is at the new place.
func (r *placeRig) atNew() {
	r.t.Helper()
	repo, err := r.s.Get(r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	if repo.URL != r.other || repo.Folder != "stacks" || repo.PollInterval != "9m" || repo.SyncError != "" {
		r.t.Fatal(repo)
	}
	if got := r.states(r.id); !maps.Equal(got, map[string]string{"stacks/web": Added, "stacks/db": Added, "stacks/old": Gone, "stacks/new": NotAdded}) {
		r.t.Fatal(got)
	}
	for name, auto := range map[string]bool{"web": true, "db": false, "old": false} {
		st, err := r.stacks.Get(store.StackID(name))
		if err != nil {
			r.t.Fatal(err)
		}
		if g := st.Git; g.URL != r.other || g.Folder != "stacks/"+name || g.AutoDeploy != auto || g.PollInterval != "9m" || g.Repository != r.id || !g.ReadOnly || st.Host != "host-1" {
			r.t.Fatalf("%s: %+v", name, g)
		}
		if held, err := r.stacks.SourceMoved(store.StackID(name)); err != nil || held != (name != "db") {
			r.t.Fatal(name, "held:", held, err)
		}
		if same := st.SameFiles; (same != nil) != (name == "db") || same != nil && len(same.Earlier) != 2 {
			r.t.Fatal(name, same)
		}
	}
	if r.read("web", "compose.pkl") != recipe+"// moved\n" {
		r.t.Fatal("web has other files")
	}
	old, err := r.stacks.Get("old")
	if err != nil || old.Git.SyncError != gitpkg.ErrFolderGone.Error() {
		r.t.Fatal(old.Git, err)
	}
	if _, err := r.stacks.ReadFile("old", "compose.pkl"); err == nil {
		r.t.Fatal("a stack has files of the old place")
	}
	if left, _ := filepath.Glob(filepath.Join(r.data, "repositories", ".new-*")); len(left) != 0 || r.s.Settled(r.id) != nil {
		r.t.Fatal("something is left:", left)
	}
	// It goes on from there.
	if moved := r.sync(r.id); len(moved) != 0 {
		r.t.Fatal(moved)
	}
}

func TestPlaceIsReviewedAndThenChanged(t *testing.T) {
	t.Parallel()
	r := newPlaceRig(t)
	ctx := context.Background()
	before := r.files()
	review := r.review(r.change())
	if !maps.Equal(before, r.files()) {
		t.Fatal("a review changed something")
	}
	moves := map[string]StackMove{}
	for _, m := range review.Stacks {
		moves[m.Stack] = m
	}
	web, db, old := moves["web"], moves["db"], moves["old"]
	if web.From != "apps/web" || web.Folder != "stacks/web" || string(web.Current["site.conf"]) != "old" || string(web.Incoming["site.conf"]) != "new" ||
		db.Folder != "stacks/db" || db.Gone || old.Folder != "stacks/old" || !old.Gone || !slices.Equal(review.New, []Folder{{"stacks/new", "compose.pkl"}}) {
		t.Fatalf("%+v", review)
	}
	if again := r.review(r.change()); again.Token != review.Token {
		t.Fatal("the same review has another token")
	}
	for name, token := range map[string]string{"none": "", "another": "x"} {
		if err := r.s.ChangePlace(ctx, r.id, r.change(), token, "owner"); !errors.Is(err, ErrStale) {
			t.Fatal(name, err)
		}
	}
	// What was not reviewed is not changed: another interval, or another commit.
	c := r.change()
	c.PollInterval = new("8m")
	if err := r.s.ChangePlace(ctx, r.id, c, review.Token, "owner"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if web.Same || !web.Held || !db.Same || db.Held || old.Same || !old.Held {
		t.Fatalf("%+v", review.Stacks)
	}
	// Nor is a stack as it was when its recipe imports from outside a folder that
	// moves, or may.
	for _, shared := range []func(context.Context, string) ([]string, error){
		func(context.Context, string) ([]string, error) { return []string{"shared/web.pkl"}, nil },
		func(context.Context, string) ([]string, error) { return nil, errors.New("cannot be listed") },
	} {
		r.s.git.Shared = shared
		for _, m := range r.review(r.change()).Stacks {
			if m.Same || !m.Held {
				t.Fatalf("%+v", m)
			}
		}
	}
	r.s.git.Shared = nil
	review = r.review(r.change())
	r.open.held = nil
	if err := r.s.ChangePlace(ctx, r.id, r.change(), review.Token, "owner"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.open.held, []string{"db", "old", "web"}) {
		t.Fatal("not every stack's requests were held:", r.open.held)
	}
	r.atNew()
	if st, err := r.stacks.Get("web"); err != nil || st.ChangedBy["owner"].IsZero() {
		t.Fatal("who changed it is not recorded", err)
	}
	if err := r.stacks.AgentSourceSeen("web", time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if held, err := r.stacks.AgentUnseen("web"); err != nil || held {
		t.Fatal("still held after a person's apply", err)
	}
}

// A stack that is held for an agent stays so, whatever its files are.
func TestPlaceKeepsAnAgentsHold(t *testing.T) {
	t.Parallel()
	r := newPlaceRig(t)
	for _, name := range []string{"web", "db"} {
		if err := r.stacks.MarkAgentSource(store.StackID(name), ""); err != nil {
			t.Fatal(err)
		}
	}
	review := r.review(r.change())
	for _, m := range review.Stacks {
		if !m.Held {
			t.Fatal(m.Stack, "is said to go on")
		}
	}
	if err := r.s.ChangePlace(context.Background(), r.id, r.change(), review.Token, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "db"} {
		held, err := r.stacks.AgentUnseen(store.StackID(name))
		moved, e := r.stacks.SourceMoved(store.StackID(name))
		if err != nil || e != nil || !held || moved {
			t.Fatal(name, held, moved, err, e)
		}
	}
}

func TestPlaceBranchKeepsFolders(t *testing.T) {
	t.Parallel()
	r := newPlaceRig(t)
	r.git("checkout", "-qb", "next")
	r.commit(map[string]string{"apps/web/site.conf": "next"})
	c := PlaceChange{Branch: new("next")}
	review := r.review(c)
	r.commit(map[string]string{"unrelated": "x"})
	if err := r.s.ChangePlace(context.Background(), r.id, c, review.Token, "owner"); !errors.Is(err, ErrStale) {
		t.Fatal("a commit that nobody reviewed was taken:", err)
	}
	if err := r.s.ChangePlace(context.Background(), r.id, c, r.review(c).Token, "owner"); err != nil {
		t.Fatal(err)
	}
	r.commit(map[string]string{"apps/web/compose.pkl": recipe + "// later\n"})
	if moved := r.sync(r.id); !slices.Equal(moved, []string{"web"}) || r.read("web", "compose.pkl") != recipe+"// later\n" {
		t.Fatal(moved)
	}
	// A recipe that comes back is taken.
	r.commit(map[string]string{"apps/old": ""})
	r.sync(r.id)
	r.commit(map[string]string{"apps/old/compose.pkl": recipe})
	if moved := r.sync(r.id); !slices.Equal(moved, []string{"old"}) && !slices.Equal(moved, []string(nil)) {
		t.Fatal(moved)
	}
	if st, err := r.stacks.Get("old"); err != nil || st.Git.SyncError != "" {
		t.Fatal(st, err)
	}
}

func TestIntervalAloneNeedsNoReview(t *testing.T) {
	t.Parallel()
	r := newPlaceRig(t)
	if err := r.s.ChangePlace(context.Background(), r.id, PlaceChange{PollInterval: new("7m")}, "", "owner"); err != nil {
		t.Fatal(err)
	}
	repo, err := r.s.Get(r.id)
	st, e := r.stacks.Get("web")
	if err != nil || e != nil || repo.PollInterval != "7m" || st.Git.PollInterval != "7m" {
		t.Fatal(repo, err, e)
	}
	if held, err := r.stacks.AgentUnseen("web"); err != nil || held {
		t.Fatal("held for an interval", err)
	}
	var field *FieldError
	if err := r.s.ChangePlace(context.Background(), r.id, PlaceChange{PollInterval: new("1s")}, "", "owner"); !errors.As(err, &field) || field.Field != "poll_interval" {
		t.Fatal(err)
	}
	if _, err := r.s.ReviewPlace(context.Background(), r.id, PlaceChange{URL: new("https://user:synthetic@example.invalid/x.git")}); !errors.As(err, &field) || strings.Contains(err.Error(), "synthetic") {
		t.Fatal(err)
	}
	if _, err := r.s.ReviewPlace(context.Background(), r.id, PlaceChange{}); !errors.As(err, &field) {
		t.Fatal(err)
	}
}

// Whatever is open on one stack refuses the whole change.
func TestPlaceRespectsWhatIsOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, open := range map[string]func(t *testing.T, r *placeRig) (undo func()){
		"request": func(_ *testing.T, r *placeRig) func() {
			r.open.open = true
			return func() { r.open.open = false }
		},
		"requests not readable": func(_ *testing.T, r *placeRig) func() {
			r.open.unreadable = true
			return func() { r.open.unreadable = false }
		},
		"pending change": func(t *testing.T, r *placeRig) func() {
			if err := r.s.SetAllowChanges(r.id, true); err != nil {
				t.Fatal(err)
			}
			st, err := r.stacks.Get("db")
			if err == nil {
				err = r.s.WriteFile(ctx, st, "compose.pkl", recipe+"// typed\n", "someone")
			}
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = r.s.Discard(st) }
		},
		"change not readable": func(t *testing.T, r *placeRig) func() {
			at := r.s.changePath(r.id, "db")
			if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte("{"), 0o600)); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(at) }
		},
		"a container's data": func(t *testing.T, r *placeRig) func() {
			at := filepath.Join(r.data, "stacks/db/repo/apps/db/data")
			if err := os.WriteFile(at, []byte("mine"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(at) }
		},
		"stack not readable": func(t *testing.T, r *placeRig) func() {
			at := filepath.Join(r.data, "stacks/broken")
			if err := os.Mkdir(at, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(at) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlaceRig(t)
			token := r.review(r.change()).Token
			undo := open(t, r)
			before := r.files()
			if err := r.s.ChangePlace(ctx, r.id, r.change(), token, "owner"); err == nil {
				t.Fatal("changed")
			} else {
				t.Log(err)
			}
			if !maps.Equal(before, r.files()) {
				t.Fatal("something changed")
			}
			undo()
			if err := r.s.ChangePlace(ctx, r.id, r.change(), token, "owner"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Wherever Brine stops, it is the old place or, once Brine has gone on, the new.
func TestPlaceAfterACrash(t *testing.T) {
	const steps = 10 // two renames for each stack and for the checkout, and two more
	for at := range steps + 1 {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newPlaceRig(t)
			token := r.review(r.change()).Token
			n := 0
			r.s.renameFault = func() error {
				if n++; n > at {
					return errors.New("synthetic stop")
				}
				return nil
			}
			err := r.s.ChangePlace(ctx, r.id, r.change(), token, "owner")
			if at == steps {
				if err != nil {
					t.Fatal(err)
				}
				r.atNew()
				return
			}
			if !errors.Is(err, ErrUnfinished) {
				t.Fatal(err)
			}
			// Nothing reads the half of it.
			if _, err := r.s.Get(r.id); !errors.Is(err, ErrUnfinished) {
				t.Fatal(err)
			}
			if _, err := r.s.Sync(ctx, r.id); !errors.Is(err, ErrUnfinished) {
				t.Fatal(err)
			}
			if r.stacks, err = testutil.NewFSStore(r.data); err != nil {
				t.Fatal(err)
			}
			r.s = New(r.data, r.stacks, gitpkg.New(), nil, func(context.Context, store.StackID) (func(), error) { return func() {}, nil })
			r.s.finishAll(ctx)
			r.atNew()
		})
	}
}
