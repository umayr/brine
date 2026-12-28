package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/durable"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
)

// A repository's place is its address, branch and folder, and whether its
// submodules are fetched. A change of it is made whole in a folder of its own:
// the new checkout, and the new copy of every stack. Renaming that folder to
// "next" in the repository's own is the change. What follows only moves things
// to where they belong, and is done again until it is complete, also after a
// crash. Until then the repository cannot be read and its stacks not be planned.

// PlaceChange is what to change of a repository. What is nil stays.
type PlaceChange struct {
	URL          *string `json:"url"`
	Branch       *string `json:"branch"`
	Folder       *string `json:"folder"`
	PollInterval *string `json:"poll_interval"`
	Submodules   *bool   `json:"submodules"`
}

// PlaceReview is what a change of a repository's place would do.
type PlaceReview struct {
	Repository Repository // as it would be
	Submodules []gitpkg.Submodule
	Stacks     []StackMove
	New        []Folder // that no stack uses
	// Token names exactly what was shown; Change takes it back.
	Token string
	// stage holds the new checkout.
	stage string
}

// StackMove is one stack of the repository at the new place.
type StackMove struct {
	ID                store.StackID
	Stack, Entrypoint string
	From, Folder      string
	Gone              bool   // the new place has no recipe there
	Note              string // why its files cannot all be shown or planned
	Same              bool   // its files are exactly those it has
	Held              bool   // nothing deploys it by itself until a person has applied a plan
	Current, Incoming map[string][]byte
	// Commit and Submodules are of the files it has now.
	Commit     string
	Submodules []gitpkg.Submodule
}

// BusyError refuses a change of place for one of the repository's stacks.
type BusyError struct{ Stack, Why string }

func (e *BusyError) Error() string { return e.Stack + ": " + e.Why + ". Nothing was changed" }

// ErrUnfinished means a change of the repository's place was made and Brine has
// not finished taking it over.
var ErrUnfinished = errors.New("the change of this repository's address is not complete yet; Brine goes on with it by itself")

// Requests is what the service asks about the stacks' requests to their hosts.
type Requests interface {
	// Hold lets no request or change of target start.
	Hold(ctx context.Context, stack store.StackID) (func(), error)
	Unresolved(stack store.StackID) (bool, error)
}

// SetRequests is startup-only. It is not given to New, as what answers is made
// with the Service: deploys ask it whether a repository has settled.
func (s *Service) SetRequests(r Requests) { s.requests = r }

func (s *Service) next(id string) string { return filepath.Join(s.root, id, "next") }

// Settled is ErrUnfinished while the repository's stacks may be half way to its
// new place.
func (s *Service) Settled(id string) error {
	if _, err := os.Lstat(s.next(id)); !errors.Is(err, fs.ErrNotExist) {
		return ErrUnfinished
	}
	return nil
}

// changed is r with the change, and whether its place is another.
func (c PlaceChange) changed(r Repository) (Repository, bool, error) {
	spec := Spec{URL: r.URL, Branch: r.Branch, Folder: r.Folder, PollInterval: r.PollInterval}
	for to, from := range map[*string]*string{&spec.URL: c.URL, &spec.Branch: c.Branch, &spec.Folder: c.Folder, &spec.PollInterval: c.PollInterval} {
		if from != nil {
			*to = *from
		}
	}
	if err := spec.check(); err != nil {
		return r, false, err
	}
	to := r
	to.URL, to.Branch, to.Folder, to.PollInterval = spec.URL, spec.Branch, spec.Folder, spec.PollInterval
	if c.Submodules != nil {
		to.Submodules = *c.Submodules
	}
	return to, to.URL != r.URL || to.Branch != r.Branch || to.Folder != r.Folder || to.Submodules != r.Submodules, nil
}

// ReviewPlace fetches the new place into a folder of its own and reports what
// the change would do. It changes nothing.
func (s *Service) ReviewPlace(ctx context.Context, id string, c PlaceChange) (*PlaceReview, error) {
	r, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	to, moved, err := c.changed(r)
	if err != nil {
		return nil, err
	}
	if !moved {
		return nil, &FieldError{"url", "nothing would change"}
	}
	var out *PlaceReview
	return out, s.place(ctx, r, to, func(review *PlaceReview) error {
		out = review
		return nil
	})
}

// ChangePlace makes the change that ReviewPlace showed as token, for by. A
// change of the interval alone needs no review. Nothing is deployed. A stack with
// the same files goes on as before, and until a person has applied a plan of any
// other, nothing deploys that by itself.
func (s *Service) ChangePlace(ctx context.Context, id string, c PlaceChange, token, by string) error {
	r, err := s.Get(id)
	if err != nil {
		return err
	}
	to, moved, err := c.changed(r)
	if err != nil {
		return err
	}
	if !moved {
		return s.setInterval(id, to.PollInterval)
	}
	return s.place(ctx, r, to, func(review *PlaceReview) error {
		if token == "" || token != review.Token {
			return ErrStale
		}
		return s.take(ctx, review, by)
	})
}

func (s *Service) setInterval(id, interval string) error {
	using, err := s.Using(id)
	if err != nil {
		return ErrUnknownUse
	}
	defer s.hold(id)()
	r, err := s.Get(id)
	if err != nil {
		return err
	}
	r.PollInterval = interval
	if s.save(filepath.Join(s.root, id), r) != nil {
		return errors.New("the interval could not be saved")
	}
	for _, st := range using {
		if err := s.stacks.SetPollInterval(st.Name, interval); err != nil {
			return fmt.Errorf("the interval is saved for the repository, and could not be saved for %s", st.Name)
		}
	}
	return nil
}

// place clones to and calls do with what the change from r to it comes to, while
// nothing else changes the repository or its stacks.
func (s *Service) place(ctx context.Context, r, to Repository, do func(*PlaceReview) error) error {
	stage, err := s.clone(ctx, &to)
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	using, release, err := s.holdAll(ctx, r.ID)
	if err != nil {
		return err
	}
	defer release()
	defer s.hold(r.ID)()
	now, err := s.Get(r.ID)
	if err != nil {
		return err
	}
	if now.URL != r.URL || now.Branch != r.Branch || now.Folder != r.Folder || now.Submodules != r.Submodules {
		return ErrStale
	}
	to.AllowChanges = now.AllowChanges
	if unreadable, err := s.stacks.Unreadable(); err != nil || len(unreadable) > 0 {
		return ErrUnknownUse
	}
	for _, st := range using {
		if err := s.free(ctx, st); err != nil {
			return err
		}
	}
	review, err := s.reviewPlace(ctx, now, to, stage, using)
	if err != nil {
		return err
	}
	return do(review)
}

// holdAll takes the locks of every stack of the repository, in order.
func (s *Service) holdAll(ctx context.Context, id string) (_ []*store.Stack, release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var held []func()
	free := func() {
		for _, unlock := range slices.Backward(held) {
			unlock()
		}
	}
	defer func() {
		if err != nil {
			free()
		}
	}()
	list := func() ([]*store.Stack, error) {
		using, err := s.Using(id)
		if err != nil {
			return nil, ErrUnknownUse
		}
		slices.SortFunc(using, func(a, b *store.Stack) int { return strings.Compare(a.Name, b.Name) })
		return using, nil
	}
	before, err := list()
	if err != nil {
		return nil, nil, err
	}
	take := []func(context.Context, *store.Stack) (func(), error){
		func(ctx context.Context, st *store.Stack) (func(), error) { return s.lock(ctx, st.Name) },
	}
	if s.requests != nil {
		take = append(take, func(ctx context.Context, st *store.Stack) (func(), error) { return s.requests.Hold(ctx, st.ID) })
	}
	for _, take := range take {
		for _, st := range before {
			unlock, err := take(ctx, st)
			if err != nil {
				return nil, nil, &BusyError{st.Name, "something else is being done with it; try again when that has ended"}
			}
			held = append(held, unlock)
		}
	}
	// As they are now that nothing else changes them.
	after, err := list()
	if err != nil {
		return nil, nil, err
	}
	if !slices.EqualFunc(before, after, func(a, b *store.Stack) bool { return a.ID == b.ID }) {
		return nil, nil, ErrStale
	}
	return after, free, nil
}

// free refuses while something of the stack is open that the change would cut
// off or lose. What cannot be read is taken for that.
func (s *Service) free(ctx context.Context, st *store.Stack) error {
	switch _, err := s.Change(st); {
	case err == nil:
		return &BusyError{st.Name, "it has a pending change of its files; push or discard that first"}
	case !errors.Is(err, ErrNoChange):
		return &BusyError{st.Name, err.Error()}
	}
	if s.requests != nil {
		open, err := s.requests.Unresolved(st.ID)
		if err != nil {
			return &BusyError{st.Name, "whether a request to its host is open cannot be read"}
		}
		if open {
			return &BusyError{st.Name, "a request to its host has no final answer yet"}
		}
	}
	repo, err := s.stacks.RepoDir(st.Name)
	if err != nil {
		return &BusyError{st.Name, "its files cannot be read"}
	}
	switch extra, err := s.git.Extra(ctx, repo); {
	case err != nil:
		return &BusyError{st.Name, "its files cannot be read"}
	case extra != "":
		return &BusyError{st.Name, "its folder on this machine holds " + extra + ", which is not as in the repository and would be lost; move it first"}
	}
	return nil
}

// folderAt is where the checkout of to has the stack: the same folder below the
// one that is looked in, or else the one it has.
func folderAt(root *os.Root, st *store.Stack, from, to Repository) (folder string, gone bool) {
	at := []string{st.Git.Folder}
	below, ok := st.Git.Folder, from.Folder == ""
	if !ok {
		below, ok = strings.CutPrefix(st.Git.Folder+"/", from.Folder+"/")
	}
	if ok && from.Folder != to.Folder {
		at = slices.Insert(at, 0, path.Join(to.Folder, below))
	}
	for _, folder := range at {
		if plainPath(root, path.Join(folder, st.EffectiveEntrypoint())) == nil {
			return folder, false
		}
	}
	return at[0], true
}

func (s *Service) reviewPlace(ctx context.Context, from, to Repository, stage string, using []*store.Stack) (*PlaceReview, error) {
	checkout := filepath.Join(stage, "checkout")
	out := &PlaceReview{Repository: to, stage: stage}
	commit, err := s.git.HeadRef(ctx, checkout)
	if err == nil {
		out.Submodules, err = s.git.Submodules(checkout, "")
	}
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, errors.New("the repository's files cannot be read")
	}
	defer root.Close()
	used := map[string]bool{}
	for _, st := range using {
		m := StackMove{ID: st.ID, Stack: st.Name, From: st.Git.Folder, Entrypoint: st.EffectiveEntrypoint()}
		m.Folder, m.Gone = folderAt(root, st, from, to)
		used[m.Folder] = true
		for _, module := range out.Submodules {
			if module.Error != "" && strings.HasPrefix(module.Path+"/", strings.TrimPrefix(m.Folder+"/", "/")) {
				return nil, &BusyError{st.Name, (&gitpkg.SubmoduleError{Path: module.Path, Why: module.Error}).Error()}
			}
		}
		repo, err := s.stacks.RepoDir(st.Name)
		if err == nil {
			m.Commit, err = s.git.HeadRef(ctx, repo)
		}
		if err == nil {
			m.Submodules, err = s.git.Submodules(repo, "")
		}
		if err != nil {
			return nil, &BusyError{st.Name, "its files cannot be read"}
		}
		if m.Current, err = s.folderFiles(ctx, repo, m.From); err == nil && !m.Gone {
			if m.Incoming, err = s.folderFiles(ctx, checkout, m.Folder); err == nil {
				err = s.git.Unfetched(ctx, checkout, m.Folder)
			}
		}
		if err != nil {
			m.Note = store.RedactURLs(err.Error())
		}
		if m.Note == "" && !m.Gone && maps.EqualFunc(m.Current, m.Incoming, bytes.Equal) {
			if m.Same, err = s.git.SameTracked(ctx, repo, m.From, checkout, m.Folder); err != nil {
				return nil, &BusyError{st.Name, "its files cannot be read"}
			}
			if !m.Same {
				m.Note = "only file modes or submodule commits differ"
			} else if m.From != m.Folder && s.git.ImportsShared(ctx, repo) || !s.git.SharedSame(ctx, repo, checkout, "HEAD") {
				m.Same, m.Note = false, "a file its recipe imports from outside its folder differs, or cannot be compared"
			}
		}
		held, err := s.stacks.AgentUnseen(st.ID)
		if err != nil {
			return nil, &BusyError{st.Name, "whether an agent wrote its files cannot be read"}
		}
		m.Held = held || !m.Same
		out.Stacks = append(out.Stacks, m)
	}
	for _, f := range to.Found {
		if !used[f.Path] {
			out.New = append(out.New, f)
		}
	}
	place := func(r Repository) []any { return []any{r.URL, r.Branch, r.Folder, r.Submodules, r.PollInterval} }
	var modules []string
	for _, m := range out.Submodules {
		modules = append(modules, m.Path, m.Commit, m.Error)
	}
	sealed, err := json.Marshal([]any{to.ID, place(from), place(to), commit, modules, out.Stacks})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(sealed)
	out.Token = hex.EncodeToString(sum[:])
	return out, nil
}

// placed is a stack's new source, as change.json keeps it.
type placed struct {
	Stack  store.StackID   `json:"stack"`
	Source store.GitSource `json:"source"`
	// Same is nil when it has other files there.
	Same *store.SameFiles `json:"same,omitempty"`
}

// take makes the reviewed change. The caller holds the stacks and the
// repository.
func (s *Service) take(ctx context.Context, review *PlaceReview, by string) error {
	r, checkout := review.Repository, filepath.Join(review.stage, "checkout")
	var all []placed
	if err := os.Mkdir(filepath.Join(review.stage, "stacks"), 0o700); err != nil {
		return errors.New("the change cannot be stored")
	}
	for _, m := range review.Stacks {
		src := *r.source(m.Folder)
		dest := filepath.Join(review.stage, "stacks", string(m.ID))
		if err := s.git.CopyFolder(ctx, checkout, dest, origin(r.ID), r.Branch, m.Folder, m.Entrypoint); err != nil {
			if module := (*gitpkg.SubmoduleError)(nil); errors.As(err, &module) {
				return &BusyError{m.Stack, module.Error()}
			}
			return &BusyError{m.Stack, "its files could not be copied"}
		}
		if m.Gone {
			src.SyncError = gitpkg.ErrFolderGone.Error()
			// The stack is read through its folder, which is now an empty one.
			if err := os.MkdirAll(filepath.Join(dest, filepath.FromSlash(m.Folder)), 0o700); err != nil {
				return &BusyError{m.Stack, "its files could not be copied"}
			}
		}
		var same *store.SameFiles
		if m.Same {
			var err error
			if same, err = s.keep(ctx, m, dest); err != nil {
				return &BusyError{m.Stack, "its files could not be copied"}
			}
		}
		all = append(all, placed{m.ID, src, same})
		if err := s.stacks.RecordChange(store.TmpName(m.ID), by); err != nil {
			return &BusyError{m.Stack, "who changes it could not be saved"}
		}
	}
	data, err := json.Marshal(all)
	if err == nil {
		err = os.WriteFile(filepath.Join(review.stage, "change.json"), data, 0o600)
	}
	if err == nil {
		err = s.save(review.stage, r)
	}
	if err == nil {
		durable.Everything() // all of it is on the disk before it counts
		err = os.Rename(review.stage, s.next(r.ID))
	}
	if err != nil {
		return errors.New("the change cannot be stored")
	}
	if err := s.finish(r.ID); err != nil {
		log.Printf("the new address of repository %q is not taken over completely yet", r.ID)
		return ErrUnfinished
	}
	return nil
}

// keep makes the new copy at dest of a stack with the same files go on as the one
// it has: which commits those files are of, and the times and permissions they
// have on this disk, which are part of the digest that a backup and the stack's
// page compare with the last deploy's.
func (s *Service) keep(ctx context.Context, m StackMove, dest string) (*store.SameFiles, error) {
	st, err := s.stacks.Get(store.TmpName(m.ID))
	if err != nil {
		return nil, err
	}
	repo, err := s.stacks.RepoDir(store.TmpName(m.ID))
	if err != nil {
		return nil, err
	}
	was, err := s.git.ShortRef(ctx, repo)
	if err != nil {
		return nil, err
	}
	now, err := s.git.ShortRef(ctx, dest)
	if err != nil {
		return nil, err
	}
	same := &store.SameFiles{Commit: now, Earlier: []string{was}}
	if st.SameFiles != nil && st.SameFiles.Commit == was {
		same.Earlier = append(same.Earlier, st.SameFiles.Earlier...)
	}
	names := map[string]bool{}
	for name := range m.Current {
		for ; name != "."; name = path.Dir(name) {
			names[name] = true
		}
	}
	for name := range names {
		from, to := filepath.Join(repo, filepath.FromSlash(path.Join(m.From, name))), filepath.Join(dest, filepath.FromSlash(path.Join(m.Folder, name)))
		info, err := os.Lstat(from)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			if err := os.Chmod(to, info.Mode().Perm()); err != nil {
				return nil, err
			}
		}
		at, err := unix.TimeToTimespec(info.ModTime())
		if err != nil {
			return nil, err
		}
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, to, []unix.Timespec{at, at}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, err
		}
	}
	return same, s.git.Refresh(ctx, dest)
}

// finish brings the repository and its stacks to the place in "next". Any part
// of it may have been done before. The caller holds them.
func (s *Service) finish(id string) error {
	dir, next := filepath.Join(s.root, id), s.next(id)
	old := filepath.Join(next, "old")
	data, err := os.ReadFile(filepath.Join(next, "change.json"))
	if err != nil {
		return err
	}
	var all []placed
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	if err := os.MkdirAll(old, 0o700); err != nil {
		return err
	}
	for _, p := range all {
		repo, err := s.stacks.RepoDir(store.TmpName(p.Stack))
		if err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Dir(repo)); errors.Is(err, fs.ErrNotExist) {
			continue // deleted since
		}
		if err := s.swap(filepath.Join(next, "stacks", string(p.Stack)), repo, filepath.Join(old, string(p.Stack))); err != nil {
			return err
		}
		if err := s.stacks.MoveGitSource(store.TmpName(p.Stack), p.Source, p.Same); err != nil {
			return err
		}
	}
	if err := s.swap(filepath.Join(next, "checkout"), s.checkout(id), filepath.Join(old, ".checkout")); err != nil {
		return err
	}
	if err := s.rename(filepath.Join(next, "repository.json"), filepath.Join(dir, "repository.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	done, err := os.MkdirTemp(s.root, newPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(done)
	return s.rename(next, filepath.Join(done, "next"))
}

func (s *Service) rename(from, to string) error {
	if s.renameFault != nil {
		if err := s.renameFault(); err != nil {
			return err
		}
	}
	return os.Rename(from, to)
}

// swap moves from to to, and what was there to aside, unless that is done.
func (s *Service) swap(from, to, aside string) error {
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := s.rename(to, aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return s.rename(from, to)
}

// finishAll goes on with every change of place that was cut off.
func (s *Service) finishAll(ctx context.Context) {
	unfinished, _ := filepath.Glob(filepath.Join(s.root, "*", "next"))
	for _, next := range unfinished {
		id := filepath.Base(filepath.Dir(next))
		if store.ValidateStackName(id) != nil {
			continue // one that is being made or removed
		}
		_, release, err := s.holdAll(ctx, id)
		if err != nil {
			continue
		}
		free := s.hold(id)
		if s.Settled(id) != nil && s.finish(id) != nil {
			log.Printf("the new address of repository %q is not taken over completely yet", id)
		}
		free()
		release()
	}
}

// sweep removes what a stopped Brine left of a clone.
func (s *Service) sweep() {
	left, _ := filepath.Glob(filepath.Join(s.root, newPrefix+"*"))
	for _, dir := range left {
		if info, err := os.Lstat(dir); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.RemoveAll(dir)
		}
	}
}
