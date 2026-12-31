package repos

import (
	"context"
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
	"syscall"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// Change is what people typed for one stack of a repository and nobody has
// pushed. It is no source of the stack: every plan and deploy uses the
// repository's files until a push of it has arrived.
//
// Whoever calls a method that takes a stack holds that stack's lock.
type Change struct {
	Files map[string]ChangedFile `json:"files"` // by name in the stack's folder
	By    []string               `json:"by,omitempty"`
	At    time.Time              `json:"at"`
	// Sent is the commit of a push that has not been settled: the next sync
	// fetches and looks for it. Taken is set when the remote said that it took
	// it, and Lost when the branch turned out not to have it.
	Sent  string `json:"sent,omitempty"`
	Taken bool   `json:"taken,omitempty"`
	Lost  bool   `json:"lost,omitempty"`
}

// ChangedFile is one file of a Change. Base names what the repository held when
// it was first changed, and is empty for a new file.
type ChangedFile struct {
	Base    string `json:"base,omitempty"`
	Text    string `json:"text,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

var (
	ErrChangesOff = errors.New("changes from Brine are not allowed for this stack: its repository does not say so")
	ErrNoChange   = errors.New("the stack has no pending change")
	ErrUnsettled  = errors.New("whether the last push of this change arrived is not known yet; check the repository first")
)

// SetAllowChanges sets Repository.AllowChanges. Pending changes stay.
func (s *Service) SetAllowChanges(id string, on bool) error {
	defer s.hold(id)()
	r, err := s.Get(id)
	if err != nil {
		return err
	}
	r.AllowChanges = on
	if s.save(filepath.Join(s.root, id), r) != nil {
		return errors.New("the setting could not be saved")
	}
	return nil
}

// AllowsChanges reports whether the stack's files are changed through a Change.
func (s *Service) AllowsChanges(st *store.Stack) bool {
	if s == nil || st == nil || st.Git == nil || st.Git.Repository == "" {
		return false
	}
	r, err := s.Get(st.Git.Repository)
	return err == nil && r.AllowChanges
}

func (s *Service) changePath(id string, stack store.StackID) string {
	return filepath.Join(s.root, id, "changes", string(stack)+".json")
}

// Change reads the stack's pending change, or ErrNoChange.
func (s *Service) Change(st *store.Stack) (Change, error) {
	var c Change
	if s == nil || st.Git == nil || st.Git.Repository == "" {
		return c, ErrNoChange
	}
	data, err := os.ReadFile(s.changePath(st.Git.Repository, st.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return c, ErrNoChange
	}
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	if err != nil {
		return Change{}, errors.New("the stack's pending change cannot be read")
	}
	return c, nil
}

func (s *Service) saveChange(st *store.Stack, c Change) error {
	if len(c.Files) == 0 {
		return s.dropChange(st.Git.Repository, st.ID)
	}
	at := s.changePath(st.Git.Repository, st.ID)
	err := os.MkdirAll(filepath.Dir(at), 0o700)
	if err == nil {
		err = ownerfile.WriteDocument(at, c)
	}
	if err != nil {
		return errors.New("the pending change could not be saved")
	}
	return nil
}

func (s *Service) dropChange(id string, stack store.StackID) error {
	if err := os.Remove(s.changePath(id, stack)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("the pending change could not be removed")
	}
	return nil
}

// WriteFile makes text what the stack's change holds for the file.
func (s *Service) WriteFile(ctx context.Context, st *store.Stack, file, text, by string) error {
	if store.IsBinary([]byte(text)) {
		return fmt.Errorf("%s is not text", file)
	}
	return s.changeFile(ctx, st, file, ChangedFile{Text: text}, by)
}

// DeleteFile makes the stack's change delete the file.
func (s *Service) DeleteFile(ctx context.Context, st *store.Stack, file, by string) error {
	if file == st.EffectiveEntrypoint() {
		return fmt.Errorf("cannot delete the entrypoint file %q", file)
	}
	return s.changeFile(ctx, st, file, ChangedFile{Deleted: true}, by)
}

func (s *Service) changeFile(ctx context.Context, st *store.Stack, file string, to ChangedFile, by string) error {
	if !s.AllowsChanges(st) {
		return ErrChangesOff
	}
	if err := store.ValidateGitFile(file); err != nil {
		return err
	}
	c, err := s.Change(st)
	if err != nil && !errors.Is(err, ErrNoChange) {
		return err
	}
	if c.Sent != "" {
		return ErrUnsettled
	}
	now, readErr := s.stacks.ReadFile(st.ID, file)
	was, changed := c.Files[file]
	if to.Base = was.Base; !changed {
		// The stack's own copy is what the person saw.
		repo, err := s.stacks.RepoDir(st.ID)
		if err != nil {
			return errors.New("the stack's files cannot be read")
		}
		if to.Base, err = s.git.Blob(ctx, repo, path.Join(st.Git.Folder, file)); err != nil {
			return err
		}
		if _, err := os.Lstat(filepath.Join(repo, st.Git.Folder, file)); to.Base == "" && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("%s is in the stack's folder but not in the repository; Brine leaves it alone", file)
		}
		if readErr == nil && store.IsBinary([]byte(now)) && !to.Deleted {
			return fmt.Errorf("%s is not text", file)
		}
	}
	if !to.Deleted {
		if err := s.fits(ctx, st, c, file); err != nil {
			return err
		}
	}
	if to.Deleted && to.Base == "" && !changed {
		return fmt.Errorf("%s: %w", file, fs.ErrNotExist)
	}
	if c.Files == nil {
		c.Files = map[string]ChangedFile{}
	}
	c.Files[file] = to
	if to.Deleted && to.Base == "" || !to.Deleted && to.Base != "" && readErr == nil && now == to.Text {
		delete(c.Files, file) // as it is in the repository
	}
	total := 0
	for _, f := range c.Files {
		total += len(f.Text)
	}
	if len(c.Files) > maxCompareFiles || total > maxCompareBytes {
		return fmt.Errorf("a change holds at most %d files and %d MiB", maxCompareFiles, maxCompareBytes>>20)
	}
	if by != "" && !slices.Contains(c.By, by) {
		c.By = append(c.By, by)
	}
	c.At, c.Lost = time.Now().UTC(), false
	return s.saveChange(st, c)
}

// fits refuses a file that the push could not commit: one below a file, a link
// or a submodule, or where the change has a folder or a file in its way.
func (s *Service) fits(ctx context.Context, st *store.Stack, c Change, file string) error {
	for name, f := range c.Files {
		if !f.Deleted && (strings.HasPrefix(name, file+"/") || strings.HasPrefix(file, name+"/")) {
			return fmt.Errorf("%s cannot be beside %s, which the change holds", file, name)
		}
	}
	repo, err := s.stacks.RepoDir(st.ID)
	if err != nil {
		return errors.New("the stack's files cannot be read")
	}
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		if c.Files[dir].Deleted {
			continue
		}
		info, err := os.Lstat(filepath.Join(repo, st.Git.Folder, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s is not a folder, so %s cannot be written below it", dir, file)
		}
	}
	modules, err := s.git.Submodules(repo, st.Git.Folder)
	if err != nil {
		return errors.New("the repository's submodules cannot be read")
	}
	for _, m := range modules {
		if strings.HasPrefix(path.Join(st.Git.Folder, file), m.Path+"/") {
			return fmt.Errorf("%s is in a submodule, which is changed in its own repository", file)
		}
	}
	return nil
}

// Discard forgets the stack's change, also one that cannot be read.
func (s *Service) Discard(st *store.Stack) error {
	switch c, err := s.Change(st); {
	case errors.Is(err, ErrNoChange):
		return err
	case c.Sent != "":
		return ErrUnsettled
	}
	return s.dropChange(st.Git.Repository, st.ID)
}

// files are the change's files as Git names them, in order.
func (c *Change) files(folder string) (out []gitpkg.FileChange) {
	for _, name := range slices.Sorted(maps.Keys(c.Files)) {
		f := c.Files[name]
		out = append(out, gitpkg.FileChange{Path: path.Join(folder, name), Base: f.Base, Text: f.Text, Delete: f.Deleted})
	}
	return out
}

// latest fetches the repository, which the caller holds, for a stack's change
// that can be pushed.
func (s *Service) latest(ctx context.Context, st *store.Stack) (Repository, Change, error) {
	if !s.AllowsChanges(st) {
		return Repository{}, Change{}, ErrChangesOff
	}
	c, err := s.Change(st)
	if err != nil {
		return Repository{}, c, err
	}
	if c.Sent != "" {
		return Repository{}, c, ErrUnsettled
	}
	r, err := s.fetch(ctx, st.Git.Repository, true)
	if err != nil {
		return r, c, fmt.Errorf("the repository could not be fetched, so nothing was pushed: %w", err)
	}
	return r, c, nil
}

// Review fetches the repository and shows what Push would commit.
func (s *Service) Review(ctx context.Context, st *store.Stack) (*gitpkg.FilesReview, error) {
	defer s.hold(st.Git.Repository)()
	r, c, err := s.latest(ctx, st)
	if err != nil {
		return nil, err
	}
	return s.git.ReviewFiles(ctx, s.checkout(r.ID), c.files(st.Git.Folder))
}

// Keep makes the change one of the files the repository holds now, so that a
// push of it replaces them. token is that of the review that showed them.
func (s *Service) Keep(ctx context.Context, st *store.Stack, token string) error {
	defer s.hold(st.Git.Repository)()
	r, c, err := s.latest(ctx, st)
	if err != nil {
		return err
	}
	review, err := s.git.ReviewFiles(ctx, s.checkout(r.ID), c.files(st.Git.Folder))
	if err != nil {
		return err
	}
	if review.Token != token {
		return gitpkg.ErrReviewStale
	}
	for name, f := range c.Files {
		if f.Base, err = s.git.Blob(ctx, s.checkout(r.ID), path.Join(st.Git.Folder, name)); err != nil {
			return err
		}
		c.Files[name] = f
	}
	return s.saveChange(st, c)
}

// Push commits what Review showed as token and pushes it to the repository's
// branch. After success, and where the outcome is unknown, the caller syncs the
// repository without the stack's lock: that settles the change and moves the
// stack. After any other error the change is as it was.
func (s *Service) Push(ctx context.Context, st *store.Stack, token, message string) error {
	defer s.hold(st.Git.Repository)()
	r, c, err := s.latest(ctx, st)
	if err != nil {
		return err
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = DefaultMessage(st.Name)
	}
	err = s.git.PushFiles(ctx, s.checkout(r.ID), r.URL, r.Branch, c.files(st.Git.Folder), token, message, func(commit string) error {
		// Now too, as another pull may take the commit before it is settled.
		if err := s.recordAuthors(st, c); err != nil {
			return err
		}
		c.Sent, c.Lost = commit, false
		return s.saveChange(st, c)
	})
	if c.Sent == "" || errors.Is(err, gitpkg.ErrPushUnknown) {
		return err
	}
	if err == nil {
		c.Taken = true
	} else {
		c.Sent = ""
	}
	if errors.Is(err, gitpkg.ErrSignIn) {
		// The fetch just before it was allowed.
		err = fmt.Errorf("nothing was pushed: the saved credential may lack write access: %w", err)
	}
	// If this is not saved, the next sync finds it out.
	if s.saveChange(st, c) != nil {
		log.Print("How a push of a stack's change ended could not be saved")
	}
	return err
}

// DefaultMessage is the commit message of a change without one.
func DefaultMessage(stack string) string { return "Update " + stack + " from Brine" }

// recordAuthors names whoever typed the change as having changed the stack, so
// that none of them is the second person who approves deploying it.
func (s *Service) recordAuthors(st *store.Stack, c Change) error {
	for _, by := range c.By {
		if err := s.stacks.RecordChange(st.ID, by); err != nil {
			return errors.New("who changed the stack could not be saved, so nothing was done")
		}
	}
	return nil
}

func (s *Service) unsettled(st *store.Stack) bool {
	c, err := s.Change(st)
	return err == nil && c.Sent != ""
}

// settle ends a change whose push arrived, and frees one whose push did not. It
// fetches for itself: the push may be younger than the caller's fetch.
func (s *Service) settle(ctx context.Context, st *store.Stack) error {
	c, err := s.Change(st)
	if err != nil || c.Sent == "" {
		return nil
	}
	defer s.hold(st.Git.Repository)()
	if _, err := s.fetch(ctx, st.Git.Repository, true); err != nil {
		return err
	}
	arrived, err := s.git.Holds(ctx, s.checkout(st.Git.Repository), c.Sent)
	if err != nil {
		return err
	}
	if !arrived {
		c.Sent, c.Taken, c.Lost = "", false, true
		return s.saveChange(st, c)
	}
	if err := s.recordAuthors(st, c); err != nil {
		return err
	}
	return s.dropChange(st.Git.Repository, st.ID)
}
