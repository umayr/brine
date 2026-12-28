package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
)

// The state of a folder of a repository.
const (
	Added    = "added"
	NotAdded = "not added"
	Gone     = "gone"
	Unknown  = "unknown"
)

// Row is one folder as the repository's page lists it.
type Row struct {
	Folder
	State  string   `json:"state"`
	Stacks []string `json:"stacks,omitempty"`
	Name   string   `json:"name,omitempty"` // the name offered when adding
}

// Rows lists the folders found, and those of stacks already added.
func (s *Service) Rows(r Repository) ([]Row, error) {
	using, err := s.Using(r.ID)
	if err != nil {
		return nil, err
	}
	var rows []Row
	at := map[string]int{}
	for _, f := range r.Found {
		at[f.Path] = len(rows)
		rows = append(rows, Row{Folder: f, State: NotAdded, Name: nameFor(f.Path, r.ID)})
	}
	for _, st := range using {
		i, ok := at[st.Git.Folder]
		if !ok {
			i = len(rows)
			at[st.Git.Folder] = i
			rows = append(rows, Row{Folder: Folder{st.Git.Folder, st.EffectiveEntrypoint()}})
		}
		rows[i].State, rows[i].Name = s.holds(r.ID, st), ""
		rows[i].Stacks = append(rows[i].Stacks, st.Name)
	}
	slices.SortFunc(rows, func(a, b Row) int { return strings.Compare(a.Path, b.Path) })
	return rows, nil
}

func nameFor(folder, id string) string {
	if folder == "" {
		return id
	}
	return slug(path.Base(folder), id)
}

// holds reports whether the checkout still has a stack's recipe.
func (s *Service) holds(id string, st *store.Stack) string {
	root, err := os.OpenRoot(s.checkout(id))
	if err != nil {
		return Unknown
	}
	defer root.Close()
	switch err := plainPath(root, path.Join(st.Git.Folder, st.EffectiveEntrypoint())); {
	case err == nil:
		return Added
	case errors.Is(err, fs.ErrNotExist):
		return Gone
	}
	return Unknown
}

func (r *Repository) source(folder string) *store.GitSource {
	// Read-only: the copy is Brine's, and changes are made in the repository.
	return &store.GitSource{URL: r.URL, Branch: r.Branch, Folder: folder, ReadOnly: true, PollInterval: r.PollInterval, Repository: r.ID, LastCommit: r.LastCommit, LastSyncAt: r.LastSyncAt}
}

// found is the repository and the recipe it lists for folder.
func (s *Service) found(id, folder string) (Repository, Folder, error) {
	r, err := s.Get(id)
	if err != nil {
		return r, Folder{}, err
	}
	i := slices.IndexFunc(r.Found, func(f Folder) bool { return f.Path == folder })
	if i < 0 {
		return r, Folder{}, &FieldError{"folder", "no recipe was found there"}
	}
	return r, r.Found[i], nil
}

// copyFolder makes a stack's checkout at dest.
func (s *Service) copyFolder(ctx context.Context, r Repository, f Folder, dest string) error {
	return s.git.CopyFolder(ctx, s.checkout(r.ID), dest, origin(r.ID), r.Branch, f.Path, f.File)
}

// origin is where a stack's copy pulls from: relative, so that a moved or
// restored data folder still works.
func origin(id string) string { return "../../../repositories/" + id + "/checkout" }

// Add makes a stack of a listed folder, on host ("" is Brine's own machine).
// The caller checks that the host is paired. Nothing is deployed, and
// auto-deploy is off.
func (s *Service) Add(ctx context.Context, id, folder, name, host, by string) (*store.Stack, error) {
	if err := store.ValidateNewStackName(name); err != nil {
		return nil, &FieldError{"name", err.Error()}
	}
	defer s.hold(id)()
	r, f, err := s.found(id, folder)
	if err != nil {
		return nil, err
	}
	if _, err := s.stacks.Find(name); err == nil {
		return nil, &FieldError{"name", "a stack of that name already exists"}
	}
	st, err := s.stacks.CreateGitAttempt(ctx, name, r.source(f.Path), f.File, func(ctx context.Context, dest string) error {
		return s.copyFolder(ctx, r, f, dest)
	})
	if err != nil {
		return nil, errors.New("the stack could not be created; check the name and try again")
	}
	// Held until it has its maker and its target.
	unlock, err := s.lock(ctx, st.ID)
	if err != nil {
		return nil, errors.New("the stack was created, but it is busy; check its target before deploying")
	}
	defer unlock()
	if err := s.stacks.RecordMaker(st.ID, by); err != nil {
		return nil, err
	}
	if host != "" {
		if err := s.stacks.SetHost(st.ID, host); err != nil {
			return nil, errors.New("the stack was created, but its host could not be saved; set it on the stack's page before deploying")
		}
		st.Host = host
	}
	return st, nil
}

// Comparison is a workspace stack's files beside those of a repository folder.
type Comparison struct {
	Current, Candidate          map[string][]byte
	EntryCurrent, EntryIncoming string
	// Token names exactly what was compared; Switch takes it back.
	Token string
}

const (
	maxCompareFiles = 128
	maxCompareBytes = 4 << 20
)

// Compare reads what a switch of the workspace stack name to folder would change.
func (s *Service) Compare(ctx context.Context, id, name, folder string) (Comparison, error) {
	mine, err := s.stacks.Find(name)
	if err != nil {
		return Comparison{}, &FieldError{"stack", "no such stack can be read"}
	}
	unlock, err := s.lock(ctx, mine.ID)
	if err != nil {
		return Comparison{}, errors.New("the stack is busy; try again")
	}
	defer unlock()
	defer s.hold(id)()
	_, _, c, err := s.compare(ctx, id, mine.ID, folder)
	return c, err
}

func (s *Service) compare(ctx context.Context, id string, stack store.StackID, folder string) (Repository, Folder, Comparison, error) {
	c := Comparison{Current: map[string][]byte{}, Candidate: map[string][]byte{}}
	r, f, err := s.found(id, folder)
	if err != nil {
		return r, f, c, err
	}
	st, err := s.stacks.Get(stack)
	if err != nil {
		return r, f, c, &FieldError{"stack", "no such stack can be read"}
	}
	if st.Git != nil {
		return r, f, c, &FieldError{"stack", "only a workspace stack can be switched"}
	}
	c.EntryCurrent, c.EntryIncoming = st.EffectiveEntrypoint(), f.File
	total := 0
	mine, err := s.stacks.SourceFiles(stack)
	if err != nil {
		return r, f, c, errors.New("the stack's files cannot be read")
	}
	for _, file := range mine {
		data, err := s.stacks.ReadSourceFile(stack, file)
		if err != nil {
			return r, f, c, errors.New("the stack's files cannot be read")
		}
		if total += len(data); total > maxCompareBytes || len(c.Current) == maxCompareFiles {
			return r, f, c, errTooMuch
		}
		c.Current[file] = []byte(data)
	}
	checkout := s.checkout(id)
	c.Candidate, err = s.folderFiles(ctx, checkout, f.Path)
	if err == nil {
		err = s.git.Unfetched(ctx, checkout, f.Path)
	}
	if err != nil {
		return r, f, c, err
	}
	// Maps marshal with their keys sorted.
	sealed, err := json.Marshal([]any{id, stack, f, c.EntryCurrent, c.Current, c.Candidate})
	if err != nil {
		return r, f, c, err
	}
	sum := sha256.Sum256(sealed)
	c.Token = hex.EncodeToString(sum[:])
	return r, f, c, nil
}

var errTooMuch = errors.New("the files are too many or too large to compare")

// folderFiles reads what Git tracks in folder of a checkout, to be compared.
func (s *Service) folderFiles(ctx context.Context, checkout, folder string) (map[string][]byte, error) {
	names, err := s.git.TrackedFiles(ctx, checkout, folder)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, errors.New("the repository's files cannot be read")
	}
	defer root.Close()
	files, total := map[string][]byte{}, 0
	for _, file := range names {
		full := path.Join(folder, file)
		var data []byte
		info, err := root.Lstat(full)
		switch {
		case err != nil:
		case info.Mode()&fs.ModeSymlink != 0:
			var target string
			target, err = root.Readlink(full)
			data = []byte("link to " + target + "\n")
		case info.Size() > maxCompareBytes:
			return nil, errTooMuch
		default:
			data, err = root.ReadFile(full)
		}
		if err != nil {
			return nil, fmt.Errorf("%s cannot be compared", full)
		}
		if total += len(data); total > maxCompareBytes || len(files) == maxCompareFiles {
			return nil, errTooMuch
		}
		files[file] = data
	}
	return files, nil
}

// Switch changes a workspace stack's source to the repository folder, if it
// still compares as token says. The workspace's files stay in the stack's
// folder. Nothing is deployed, and auto-deploy is off.
func (s *Service) Switch(ctx context.Context, id, name, folder, token string) error {
	mine, err := s.stacks.Find(name)
	if err != nil {
		return &FieldError{"stack", "no such stack can be read"}
	}
	unlock, err := s.lock(ctx, mine.ID)
	if err != nil {
		return errors.New("the stack is busy; try again")
	}
	defer unlock()
	defer s.hold(id)()
	r, f, c, err := s.compare(ctx, id, mine.ID, folder)
	if err != nil {
		return err
	}
	if token == "" || token != c.Token {
		return ErrStale
	}
	dest, err := s.stacks.RepoDir(mine.ID)
	if err != nil {
		return errors.New("the stack's folder cannot be used")
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		// Only what a switch that was cut off left is replaced.
		if err != nil || s.git.CopiedRecipe(ctx, dest) == "" || os.RemoveAll(dest) != nil {
			return errors.New("the stack's folder holds something named repo; move it first")
		}
	}
	// The stack may have a change left from before.
	if err := s.dropChange(r.ID, mine.ID); err != nil {
		return err
	}
	err = s.copyFolder(ctx, r, f, dest)
	if err == nil {
		s.versions.Saved(ctx, mine.ID, "", history.Outside)
		err = s.stacks.SwitchToGit(mine.ID, r.source(f.Path), f.File)
	}
	if err != nil {
		_ = os.RemoveAll(dest)
		return errors.New("the stack could not be switched; its source is unchanged")
	}
	return nil
}
