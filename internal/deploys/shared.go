package deploys

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// repository is dill.Runner.Repository.
func (s *Service) repository(ctx context.Context, name string) (*dill.Repository, error) {
	stack, err := s.stacks.Get(name)
	if err != nil || stack.Git == nil || stack.Git.Folder == "" || s.git == nil {
		return nil, err
	}
	repo, err := s.stacks.RepoDir(name)
	if err != nil {
		return nil, err
	}
	commit, err := s.git.HeadRef(ctx, repo)
	if err != nil {
		return nil, err
	}
	folder := path.Clean(stack.Git.Folder)
	return &dill.Repository{Folder: folder, Write: func(ctx context.Context, dest string) error {
		return s.git.WritePkl(ctx, repo, commit, folder, dest)
	}}, nil
}

// shared are the modules that the recipe of a stack from Git imports from
// outside its folder, by their path in the repository, and own those of its
// folder. files are the stack's. Pkl is only asked when a module of its own names
// a folder above it.
func (s *Service) shared(ctx context.Context, stack *store.Stack, repo string, files []string) (shared, own map[string][]byte, err error) {
	if stack.Git.Folder == "" {
		return nil, nil, nil
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	own = map[string][]byte{}
	leaves := false
	for _, name := range files {
		if name = path.Join(stack.Git.Folder, name); path.Ext(name) != ".pkl" {
			continue
		}
		// One that cannot be read is Pkl's to refuse, if the recipe imports it.
		if text, err := root.ReadFile(name); err == nil {
			own[name] = text
			leaves = leaves || dill.LeavesFolder(string(text))
		}
	}
	if !leaves {
		return nil, own, nil
	}
	if s.dill == nil {
		return nil, nil, errors.New("the files it imports from its repository cannot be listed")
	}
	shared, err = s.dill.Shared(ctx, stack.PklPath)
	return shared, own, err
}

// searches finds the imports that name no single file: import* and ".../x.pkl".
var searches = regexp.MustCompile(`import\*|"\.\.\./`)

// sharedNames is git.Runner.Shared.
func (s *Service) sharedNames(ctx context.Context, repo string) ([]string, error) {
	stack, err := s.stacks.Get(filepath.Base(filepath.Dir(repo)))
	if err != nil {
		return nil, err
	}
	files, err := s.git.TrackedFiles(ctx, repo, stack.Git.Folder)
	if err != nil {
		return nil, err
	}
	shared, own, err := s.shared(ctx, stack, repo, files)
	if err != nil || len(shared) == 0 {
		return nil, err
	}
	for _, modules := range []map[string][]byte{shared, own} {
		for _, text := range modules {
			if searches.Match(text) {
				return nil, errors.New("a file added later can be one it imports")
			}
		}
	}
	return slices.Sorted(maps.Keys(shared)), nil
}

// RepositoryModules are Modules, and those that the stack's recipe imports from
// its repository outside its folder, such as a template: each by its path from
// the top of the repository. folder is the stack's there. Where what it imports
// cannot be listed, modules holds the folder's, with the error. Nothing is
// evaluated.
func (s *Service) RepositoryModules(ctx context.Context, name string, read func(stack, file string) (string, error)) (modules map[string]string, folder string, err error) {
	stack, err := s.stacks.Get(name)
	if err != nil {
		return nil, "", err
	}
	own, err := Modules(s.stacks, name, read)
	if err != nil {
		return nil, "", err
	}
	if stack.Git == nil || stack.Git.Folder == "" {
		return own, "", nil
	}
	folder, modules = stack.Git.Folder, map[string]string{}
	for file, text := range own {
		modules[path.Join(folder, file)] = text
	}
	repo, err := s.stacks.RepoDir(name)
	if err != nil {
		return modules, folder, err
	}
	shared, _, err := s.shared(ctx, stack, repo, slices.Collect(maps.Keys(own)))
	for at, text := range shared {
		modules[at] = string(text)
	}
	return modules, folder, err
}
