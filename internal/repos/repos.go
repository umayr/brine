// Package repos keeps connected Git repositories: one checkout and one poll for
// each, and the stacks added from its folders. Looking through a repository
// reads files only; no recipe is evaluated.
package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/store"
)

// Repository is a connected repository. Its credential is the one saved for
// the address's host, as for any Git stack.
type Repository struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Branch       string `json:"branch"`
	Folder       string `json:"folder,omitempty"` // where to look; empty is all of it
	PollInterval string `json:"poll_interval,omitempty"`
	// AllowChanges lets an owner push changes of its stacks' files. See Change.
	AllowChanges bool `json:"allow_changes,omitempty"`
	// Submodules has a fetch take the repository's submodules too.
	Submodules bool       `json:"submodules,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSyncAt *time.Time `json:"last_sync_at,omitempty"`
	LastCommit string     `json:"last_commit,omitempty"`
	SyncError  string     `json:"sync_error,omitempty"`
	// Rewritten is set when the branch no longer continues what Brine has, and
	// nothing is taken from it until the owner says so.
	Rewritten bool     `json:"rewritten,omitempty"`
	Found     []Folder `json:"found,omitempty"`
	// Partial says what the last search left out.
	Partial string `json:"partial,omitempty"`
}

// Interval is how often the repository is fetched.
func (r *Repository) Interval() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(r.PollInterval))
	if err != nil || d <= 0 {
		return gitpkg.DefaultPoll
	}
	return max(d, gitpkg.MinimumPoll)
}

// Redacted is r as it is shown: without a password in its address.
func (r Repository) Redacted() Repository {
	r.URL = (&store.GitSource{URL: r.URL}).DisplayURL()
	return r
}

// FieldError is a request's wrong or missing field.
type FieldError struct{ Field, Problem string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Problem }

var (
	ErrNotFound = errors.New("no such repository")
	// ErrInUse refuses to remove a repository while stacks use it.
	ErrInUse = errors.New("stacks use this repository; delete them first")
	// ErrUnknownUse refuses it while it cannot be told whether any does.
	ErrUnknownUse = errors.New("a stack's data cannot be read, so it is not known whether it uses this repository")
	// ErrStale refuses a switch whose source changed since it was shown.
	ErrStale = errors.New("the source changed since it was shown; look again")
)

// Stacks is what the service needs of the stack store.
type Stacks interface {
	store.StackStore
	CreateGitAttempt(context.Context, string, *store.GitSource, string, func(context.Context, string) error) (*store.Stack, error)
	SwitchToGit(string, *store.GitSource, string) error
	MoveGitSource(string, store.GitSource, *store.SameFiles) error
	SetPollInterval(string, string) error
	Unreadable() ([]store.UnreadableStack, error)
}

// Service holds the repositories under <data-dir>/repositories.
type Service struct {
	root   string
	stacks Stacks
	git    *gitpkg.Runner
	// lock takes a stack's operation lock. A caller that needs both takes it
	// before the repository's.
	lock     func(context.Context, string) (func(), error)
	requests Requests
	// renameFault lets a test stop a change of place between any two steps.
	renameFault func() error

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func New(dataDir string, stacks Stacks, git *gitpkg.Runner, lock func(context.Context, string) (func(), error)) *Service {
	return &Service{root: filepath.Join(dataDir, "repositories"), stacks: stacks, git: git, lock: lock, locks: map[string]*sync.Mutex{}}
}

func (s *Service) hold(id string) func() {
	s.mu.Lock()
	m := s.locks[id]
	if m == nil {
		m = &sync.Mutex{}
		s.locks[id] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *Service) checkout(id string) string { return filepath.Join(s.root, id, "checkout") }

func (s *Service) record(id string) string { return filepath.Join(s.root, id, "repository.json") }

// Get reads one repository.
func (s *Service) Get(id string) (Repository, error) {
	var r Repository
	if store.ValidateStackName(id) != nil {
		return r, ErrNotFound
	}
	data, err := os.ReadFile(s.record(id))
	if errors.Is(err, os.ErrNotExist) {
		return r, ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		return r, fmt.Errorf("repository %s cannot be read", id)
	}
	r.ID = id
	return r, s.Settled(id)
}

// List reads every repository. One that cannot be read is listed with that as
// its error.
func (s *Service) List() ([]Repository, error) {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("the repositories cannot be read")
	}
	var out []Repository
	for _, e := range entries {
		if !e.IsDir() || store.ValidateStackName(e.Name()) != nil {
			continue
		}
		r, err := s.Get(e.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			r = Repository{ID: e.Name(), SyncError: err.Error()}
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Service) save(dir string, r Repository) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".repository.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "repository.json"))
}

// Spec is a repository to connect. Without PollInterval or Submodules it gets
// the default in Settings → Git.
type Spec struct {
	URL, Branch, Folder, PollInterval string
	Submodules                        *bool
}

func (s *Spec) check() error {
	s.URL, s.Branch = strings.TrimSpace(s.URL), strings.TrimSpace(s.Branch)
	s.Folder = strings.Trim(path.Clean("/"+strings.TrimSpace(s.Folder)), "/")
	if s.Branch == "" {
		s.Branch = "main"
	}
	if s.URL == "" {
		return &FieldError{"url", "is required"}
	}
	if err := gitcred.CheckURL(s.URL); err != nil {
		return &FieldError{"url", err.Error()}
	}
	if strings.HasPrefix(s.URL, "-") {
		return &FieldError{"url", "is not an address"}
	}
	if strings.HasPrefix(s.Branch, "-") {
		return &FieldError{"branch", "is not a branch name"}
	}
	s.PollInterval = strings.TrimSpace(s.PollInterval)
	if err := gitpkg.CheckInterval(s.PollInterval); err != nil {
		return &FieldError{"poll_interval", err.Error()}
	}
	return nil
}

// Connect clones a repository and lists the recipes in it. It adds no stack.
func (s *Service) Connect(ctx context.Context, spec Spec) (Repository, error) {
	var r Repository
	if err := spec.check(); err != nil {
		return r, err
	}
	r = Repository{URL: spec.URL, Branch: spec.Branch, Folder: spec.Folder, CreatedAt: time.Now().UTC()}
	var err error
	if r.PollInterval, r.Submodules, err = s.git.Settings.New(spec.PollInterval, spec.Submodules); err != nil {
		return r, err
	}
	stage, err := s.clone(ctx, &r)
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(stage)
	base := slug(strings.TrimSuffix(path.Base(strings.TrimRight(filepath.ToSlash(spec.URL), "/")), ".git"), "repository")
	for i := 1; ; i++ {
		r.ID = base
		if i > 1 {
			r.ID = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Lstat(filepath.Join(s.root, r.ID)); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil || i > 100 {
			return r, errors.New("the repository cannot be stored")
		}
	}
	if err := s.save(stage, r); err != nil {
		return r, errors.New("the repository cannot be stored")
	}
	if err := os.Rename(stage, filepath.Join(s.root, r.ID)); err != nil {
		return r, errors.New("the repository cannot be stored")
	}
	return r, nil
}

// clone makes a checkout of r in a new folder, which the caller removes, and
// fills in what it holds. The folder's name says that it is no repository.
func (s *Service) clone(ctx context.Context, r *Repository) (stage string, err error) {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return "", errors.New("the repository cannot be stored")
	}
	if stage, err = os.MkdirTemp(s.root, newPrefix); err != nil {
		return "", errors.New("the repository cannot be stored")
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(stage)
		}
	}()
	checkout := filepath.Join(stage, "checkout")
	if err := s.git.Clone(fetching(ctx, r, true), r.URL, r.Branch, checkout); err != nil {
		for _, known := range []error{gitpkg.ErrSignIn, gitpkg.ErrNoBranch} {
			if errors.Is(err, known) {
				return "", errors.Join(gitpkg.ErrClone, known)
			}
		}
		return "", gitpkg.ErrClone
	}
	now := time.Now().UTC()
	r.LastSyncAt, r.SyncError, r.Rewritten = &now, "", false
	r.LastCommit, _ = s.git.ShortRef(ctx, checkout)
	if r.Found, r.Partial, err = s.search(checkout, r.Folder); err != nil {
		return "", &FieldError{"folder", err.Error()}
	}
	return stage, nil
}

const newPrefix = ".new-"

// fetching has Git fetch what r's settings say. again asks for a submodule that
// failed without waiting.
func fetching(ctx context.Context, r *Repository, again bool) context.Context {
	if r.Submodules {
		return gitpkg.WithEachSubmodule(ctx, again)
	}
	return ctx
}

// slug makes a stack or repository name of a folder's or repository's name.
func slug(from, fallback string) string {
	name := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
			return c
		}
		return '-'
	}, strings.ToLower(from))
	name = strings.Trim(name[:min(len(name), 58)], "-_")
	if name == "" {
		return fallback
	}
	return name
}

// Using names the stacks added from a repository.
func (s *Service) Using(id string) ([]*store.Stack, error) {
	all, err := s.stacks.List()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(st *store.Stack) bool { return st.Git == nil || st.Git.Repository != id }), nil
}

// Remove forgets a repository that no stack uses.
func (s *Service) Remove(id string) error {
	defer s.hold(id)()
	if _, err := s.Get(id); err != nil {
		return err
	}
	using, err := s.Using(id)
	if err != nil {
		return ErrUnknownUse
	}
	if len(using) > 0 {
		return ErrInUse
	}
	if unreadable, err := s.stacks.Unreadable(); err != nil || len(unreadable) > 0 {
		return ErrUnknownUse
	}
	return os.RemoveAll(filepath.Join(s.root, id))
}

type quietPull struct{}

func (quietPull) Started() error       { return nil }
func (quietPull) Finished(bool, error) {}

// Fetch brings the repository's checkout up to date and searches it again when
// it changed. It touches no stack.
func (s *Service) Fetch(ctx context.Context, id string) (Repository, error) {
	defer s.hold(id)()
	return s.fetch(ctx, id, true)
}

// fetch is Fetch for a caller that holds the repository. again is as fetching
// has it.
func (s *Service) fetch(ctx context.Context, id string, again bool) (Repository, error) {
	r, err := s.Get(id)
	if err != nil {
		return r, err
	}
	dir := s.checkout(id)
	ctx = gitpkg.WithPullObserver(ctx, quietPull{})
	changed := false
	if err = s.git.CheckBranch(ctx, dir, r.Branch); err == nil {
		changed, err = s.git.Pull(fetching(ctx, &r, again), dir)
	}
	return r, s.fetched(ctx, &r, changed, err)
}

// UseRemote takes a branch whose history was replaced. The stacks added from
// the repository stop deploying by themselves, so that a person looks first.
func (s *Service) UseRemote(ctx context.Context, id string) error {
	using, err := s.Using(id)
	if err != nil {
		return err
	}
	for _, st := range using {
		if !st.Git.AutoDeploy {
			continue
		}
		src := *st.Git
		src.AutoDeploy = false
		if err := s.stacks.UpdateGitSource(st.Name, &src); err != nil {
			return fmt.Errorf("auto-deploy of %s could not be turned off, so nothing was taken", st.Name)
		}
	}
	defer s.hold(id)()
	r, err := s.Get(id)
	if err != nil {
		return err
	}
	dir := s.checkout(id)
	review, err := s.git.ReviewRemote(ctx, dir, r.Branch)
	if err == nil {
		_, err = s.git.UseRemote(fetching(ctx, &r, true), dir, r.Branch, review.Token, nil)
	}
	return s.fetched(ctx, &r, true, err)
}

// fetched records what a fetch came to. The caller holds the repository.
func (s *Service) fetched(ctx context.Context, r *Repository, changed bool, err error) error {
	now := time.Now().UTC()
	r.LastSyncAt = &now
	if err == nil && (changed || r.SyncError != "") {
		r.LastCommit, _ = s.git.ShortRef(ctx, s.checkout(r.ID))
		r.Found, r.Partial, err = s.search(s.checkout(r.ID), r.Folder)
		// The folder to look in went away: nothing is found there, and the
		// stacks still have to be told.
		if errors.Is(err, errNoFolder) {
			r.Partial, err = err.Error(), nil
		}
	}
	r.SyncError, r.Rewritten = "", false
	if err != nil {
		r.SyncError, r.Rewritten = store.RedactURLs(err.Error()), errors.Is(err, gitpkg.ErrDiverged)
	}
	if saveErr := s.save(filepath.Join(s.root, r.ID), *r); saveErr != nil {
		return errors.Join(err, errors.New("the repository's state cannot be saved"))
	}
	return err
}

// Sync fetches the repository and moves each stack added from it whose folder
// changed. It names the stacks that moved. It deploys nothing. Its error is the
// repository's: a stack that cannot be moved says why itself.
func (s *Service) Sync(ctx context.Context, id string) ([]string, error) {
	return s.sync(ctx, id, true)
}

func (s *Service) sync(ctx context.Context, id string, again bool) ([]string, error) {
	release := s.hold(id)
	_, err := s.fetch(ctx, id, again)
	release()
	if err != nil {
		return nil, err
	}
	using, err := s.Using(id)
	if err != nil {
		return nil, err
	}
	var moved []string
	for _, st := range using {
		repo, err := s.stacks.RepoDir(st.Name)
		if err != nil || !s.unsettled(st) && (st.Git.SyncError == "" && !s.git.FolderChanged(ctx, s.checkout(id), repo) ||
			st.Git.SyncError == gitpkg.ErrFolderGone.Error() && s.holds(id, st) == Gone) {
			continue
		}
		if s.pull(ctx, st.Name, repo) {
			moved = append(moved, st.Name)
		}
	}
	return moved, nil
}

// pull settles a push of the stack's change, brings its copy up to the checkout
// and reports whether it moved.
// PullAndRecord keeps a failure on the stack; a busy stack waits for the next
// sync.
func (s *Service) pull(ctx context.Context, name, repo string) bool {
	unlock, err := s.lock(ctx, name)
	if err != nil {
		return false
	}
	defer unlock()
	st, err := s.stacks.Get(name)
	if err != nil || st.Git == nil || s.settle(ctx, st) != nil {
		return false
	}
	changed, _, err := gitpkg.PullAndRecord(ctx, s.git, s.stacks, name, repo, st.Git)
	return err == nil && changed
}

// Submodules lists the repository's submodules at its commit.
func (s *Service) Submodules(id string) ([]gitpkg.Submodule, error) {
	return s.git.Submodules(s.checkout(id), "")
}
