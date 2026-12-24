package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// BuiltinSource names the catalog built into Brine.
const BuiltinSource = "brine"

// MaxSources bounds the catalogs an owner adds.
const MaxSources = 10

// Source is a catalog added by an owner: a Git repository of app folders.
type Source struct {
	ID string `json:"id"`
	// URL may hold a user name; show it redacted.
	URL    string    `json:"url"`
	Branch string    `json:"branch"`
	Added  time.Time `json:"added"`
	// Fetched is when the copy Brine reads was cloned.
	Fetched time.Time `json:"fetched"`
}

// Cloner clones a branch of a repository, as Git stacks are.
type Cloner interface {
	Clone(ctx context.Context, url, branch, destDir string) error
}

var (
	ErrSourceNotFound = errors.New("catalog not found")
	ErrAppNotFound    = errors.New("app not found")
	ErrSourceExists   = errors.New("this repository and branch is already a catalog")
	ErrTooMany        = errors.New("there are 10 catalogs already")
	ErrNoApps         = errors.New("the repository has no folder with an app.json at its top level")
	errUnreadable     = errors.New("the list of catalogs cannot be read")
)

// Sources keeps the added catalogs and their copies in the data folder. It
// fetches only when told to: nothing repeats by itself.
type Sources struct {
	file, dir string
	git       Cloner
	// mu guards the list and the copies; a clone is made without it.
	mu sync.RWMutex
}

// NewSources keeps catalogs in dataDir. Nothing is created until one is added.
func NewSources(dataDir string, git Cloner) *Sources {
	return &Sources{file: filepath.Join(dataDir, "catalogs.json"), dir: filepath.Join(dataDir, "catalogs"), git: git}
}

func (s *Sources) read() ([]Source, error) {
	data, err := os.ReadFile(s.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var list []Source
	if err != nil || json.Unmarshal(data, &list) != nil {
		return nil, errUnreadable
	}
	return list, nil
}

func (s *Sources) write(list []Source) error {
	data, err := json.Marshal(list)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.file), ".catalogs-*") // mode 0600
	if err != nil {
		return errors.New("the catalog could not be saved")
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if errors.Join(err, f.Sync(), f.Close()) != nil || os.Rename(f.Name(), s.file) != nil {
		return errors.New("the catalog could not be saved")
	}
	return nil
}

// List is the added catalogs, oldest first.
func (s *Sources) List() ([]Source, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.read()
}

// Read reads the apps of an added catalog from its copy.
func (s *Sources) Read(id string) ([]App, []Broken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list, err := s.read()
	if err != nil {
		return nil, nil, err
	}
	// Only an ID that is listed names a folder.
	if !slices.ContainsFunc(list, func(c Source) bool { return c.ID == id }) {
		return nil, nil, ErrSourceNotFound
	}
	return readCopy(filepath.Join(s.dir, id))
}

// readCopy reads a clone, confined to it: a link that leads out is not followed.
func readCopy(dir string) ([]App, []Broken, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, errors.New("the catalog's copy is missing; refresh it")
	}
	defer root.Close()
	return Read(root.FS())
}

// clone fetches into a new folder that holds at least one app folder.
func (s *Sources) clone(ctx context.Context, url, branch string) (string, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", errors.New("the catalog could not be saved")
	}
	tmp, err := os.MkdirTemp(s.dir, ".new-*")
	if err != nil {
		return "", errors.New("the catalog could not be saved")
	}
	err = s.git.Clone(ctx, url, branch, tmp)
	if err == nil {
		apps, broken, readErr := readCopy(tmp)
		if err = readErr; err == nil && len(apps)+len(broken) == 0 {
			err = ErrNoApps
		}
	}
	if err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return tmp, nil
}

// Add clones a repository and keeps it as a catalog.
func (s *Sources) Add(ctx context.Context, url, branch string) (Source, error) {
	url, branch = strings.TrimSpace(url), strings.TrimSpace(branch)
	if branch == "" {
		branch = "main"
	}
	if url == "" || len(url) > 2048 || len(branch) > 255 {
		return Source{}, errors.New("give the repository's address")
	}
	same := func(c Source) bool { return c.URL == url && c.Branch == branch }
	check := func(list []Source) error {
		if slices.ContainsFunc(list, same) {
			return ErrSourceExists
		}
		if len(list) >= MaxSources {
			return ErrTooMany
		}
		return nil
	}
	list, err := s.List()
	if err == nil {
		err = check(list)
	}
	if err != nil {
		return Source{}, err
	}
	tmp, err := s.clone(ctx, url, branch)
	if err != nil {
		return Source{}, err
	}
	defer os.RemoveAll(tmp)
	id := make([]byte, 6)
	rand.Read(id) // never fails
	now := time.Now().UTC()
	source := Source{ID: hex.EncodeToString(id), URL: url, Branch: branch, Added: now, Fetched: now}

	s.mu.Lock()
	defer s.mu.Unlock()
	if list, err = s.read(); err != nil {
		return Source{}, err
	}
	if err := check(list); err != nil {
		return Source{}, err
	}
	if os.Rename(tmp, filepath.Join(s.dir, source.ID)) != nil {
		return Source{}, errors.New("the catalog could not be saved")
	}
	if err := s.write(append(list, source)); err != nil {
		os.RemoveAll(filepath.Join(s.dir, source.ID))
		return Source{}, err
	}
	return source, nil
}

// Refresh clones a catalog again and replaces the copy. On failure the old copy
// stays.
func (s *Sources) Refresh(ctx context.Context, id string) error {
	list, err := s.List()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(c Source) bool { return c.ID == id })
	if i < 0 {
		return ErrSourceNotFound
	}
	tmp, err := s.clone(ctx, list[i].URL, list[i].Branch)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	s.mu.Lock()
	defer s.mu.Unlock()
	if list, err = s.read(); err != nil {
		return err
	}
	if i = slices.IndexFunc(list, func(c Source) bool { return c.ID == id }); i < 0 {
		return ErrSourceNotFound
	}
	dir := filepath.Join(s.dir, id)
	if os.RemoveAll(dir) != nil || os.Rename(tmp, dir) != nil {
		return errors.New("the catalog could not be saved")
	}
	list[i].Fetched = time.Now().UTC()
	return s.write(list)
}

// Remove forgets a catalog. Stacks made from it have no tie to it and stay.
func (s *Sources) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.read()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(c Source) bool { return c.ID == id })
	if i < 0 {
		return ErrSourceNotFound
	}
	if err := s.write(slices.Delete(list, i, i+1)); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(s.dir, id))
}
