package git

import (
	"context"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/store"
)

// Files is a stack's files as Brine's editor lists them.
type Files struct {
	Names []string
	// More says that there are files beyond Names, and Unlisted that what Git
	// tracks could not be listed.
	More, Unlisted bool
}

// StackFiles lists the files of a stack that are shown and edited: of a
// workspace stack those it keeps, and of a Git stack also the files Git tracks
// in its folder, never another one, a link or a name that looks like a secret.
// The entrypoint comes first.
func (r *Runner) StackFiles(ctx context.Context, stacks *store.FSStore, st *store.Stack) (Files, error) {
	names, err := stacks.Files(st.ID)
	if err != nil {
		return Files{}, err
	}
	var out Files
	if st.Git != nil {
		tracked, err := r.changeable(ctx, stacks, st)
		out.Unlisted = err != nil
		names = append(names, tracked...)
		slices.Sort(names)
		names = slices.Compact(names)
	}
	if at := slices.Index(names, st.EffectiveEntrypoint()); at > 0 {
		names = slices.Insert(slices.Delete(names, at, at+1), 0, st.EffectiveEntrypoint())
	}
	if st.Git != nil {
		if names, out.More, err = stacks.ShownGitFiles(st.ID, names); err != nil {
			return Files{}, err
		}
	}
	out.Names = names
	return out, nil
}

// changeable are the files Git tracks in a Git stack's folder that the editor
// may change: a submodule's are changed in its own repository.
func (r *Runner) changeable(ctx context.Context, stacks *store.FSStore, st *store.Stack) ([]string, error) {
	repo, err := stacks.RepoDir(st.ID)
	if err != nil {
		return nil, err
	}
	tracked, err := r.TrackedFiles(ctx, repo, st.Git.Folder)
	if err != nil {
		return nil, err
	}
	modules, err := r.Submodules(repo, st.Git.Folder)
	if err != nil {
		return nil, err
	}
	folder := cleanFolder(st.Git.Folder)
	return slices.DeleteFunc(tracked, func(name string) bool {
		full := name
		if folder != "" {
			full = folder + "/" + name
		}
		return store.ValidateGitFile(name) != nil ||
			slices.ContainsFunc(modules, func(m Submodule) bool { return strings.HasPrefix(full, m.Path+"/") })
	}), nil
}

// SaveFile writes one of a stack's files as typed, where the stack's edits go to
// its folder.
func (r *Runner) SaveFile(ctx context.Context, stacks *store.FSStore, id store.StackID, name, content string) error {
	st, err := stacks.Get(id)
	if err != nil || st.Git == nil {
		return stacks.WriteEditorFile(id, name, content)
	}
	if tracked, err := r.changeable(ctx, stacks, st); err == nil && slices.Contains(tracked, name) {
		return stacks.WriteTrackedFile(id, name, content)
	}
	return stacks.WriteFile(id, name, content)
}

// RemoveFile deletes one of a stack's files from its folder.
func (r *Runner) RemoveFile(ctx context.Context, stacks *store.FSStore, id store.StackID, name string) error {
	st, err := stacks.Get(id)
	if err == nil && st.Git != nil {
		if tracked, err := r.changeable(ctx, stacks, st); err == nil && slices.Contains(tracked, name) {
			return stacks.DeleteTrackedFile(id, name)
		}
	}
	return stacks.DeleteFile(id, name)
}
