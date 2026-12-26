package git

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// ErrFolderGone means the repository no longer has the recipe of a stack added
// from it. A pull leaves the stack the files it has.
var ErrFolderGone = errors.New("the repository no longer has this stack's recipe")

// recipeKey marks a stack's copy of a repository's folder, and names the recipe
// there.
const recipeKey = "brine.recipe"

// CopyFolder makes at dest a stack's copy of one folder of the checkout at
// source, without using the network. Its origin is remote, a path relative to
// where the copy will be. A pull of the copy takes what source then holds, and
// only when the folder changed.
func (r *Runner) CopyFolder(ctx context.Context, source, dest, remote, branch, folder, recipe string) error {
	if err := r.run(ctx, "", "clone", "--quiet", "--no-checkout", "--branch", branch, "--", source, dest); err != nil {
		return err
	}
	steps := [][]string{
		{"config", recipeKey, path.Join(folder, recipe)},
		{"remote", "set-url", "origin", remote},
		{"checkout", "--quiet", branch},
	}
	if folder != "" {
		steps = append([][]string{{"sparse-checkout", "set", "--cone", "--", folder}}, steps...)
	}
	for _, args := range steps {
		if err := r.run(ctx, dest, args...); err != nil {
			return err
		}
	}
	modules, err := r.copiedModules(ctx, source, dest, "HEAD", folder)
	if err != nil {
		return err
	}
	_, err = r.withModules(ctx, dest, modulesDir(source), modules, func() error { return nil })
	return err
}

// CopiedRecipe is the recipe a copy made by CopyFolder follows, or empty for any
// other checkout.
func (r *Runner) CopiedRecipe(ctx context.Context, repoDir string) string {
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "config", "--local", "--get", recipeKey)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// FolderChanged reports whether source's HEAD holds other files in the folder of
// the copy at repoDir than the copy does, or others where its recipe imports from
// outside it. Where that cannot be told, it did.
func (r *Runner) FolderChanged(ctx context.Context, source, repoDir string) bool {
	folder := path.Dir(r.CopiedRecipe(ctx, repoDir))
	mine, err := r.tree(ctx, repoDir, "HEAD", folder)
	if err != nil {
		return true
	}
	theirs, err := r.tree(ctx, source, "HEAD", folder)
	if err != nil || mine != theirs {
		return true
	}
	have, err := r.Submodules(repoDir, "")
	want, e := r.Submodules(source, folder)
	return err != nil || e != nil || !sameModules(have, want) || !r.SharedSame(ctx, repoDir, source, "HEAD")
}

// tree names the content of folder at revision.
func (r *Runner) tree(ctx context.Context, repoDir, revision, folder string) (string, error) {
	spec := revision + "^{tree}"
	if folder != "." {
		spec = revision + ":" + folder
	}
	out, err := r.output(ctx, repoDir, "--git-dir=.git", "rev-parse", "--verify", "--quiet", spec)
	return strings.TrimSpace(out), err
}

// pullCopy moves a stack's copy to what its origin now holds, when the folder or
// a file its recipe imports differs there. The caller holds the checkout.
func (r *Runner) pullCopy(ctx context.Context, repoDir, recipe, before string) (bool, error) {
	if err := r.run(ctx, repoDir, "fetch", "--quiet", "origin"); err != nil {
		return false, err
	}
	// The remote's history may have been replaced: what it holds now is taken.
	target, err := r.output(ctx, repoDir, "rev-parse", "--verify", "--quiet", "@{upstream}^{commit}")
	if err != nil {
		return false, fmt.Errorf("pull: nothing fetched to take: %w", err)
	}
	target = strings.TrimSpace(target)
	listed, err := r.output(ctx, repoDir, "--literal-pathspecs", "ls-tree", "--name-only", target, "--", recipe)
	if err != nil {
		return false, err
	}
	if listed == "" {
		return false, ErrFolderGone
	}
	source, err := r.output(ctx, repoDir, "--git-dir=.git", "config", "--local", "--get", "remote.origin.url")
	if err != nil {
		return false, err
	}
	if source = strings.TrimSpace(source); !filepath.IsAbs(source) {
		source = filepath.Join(repoDir, source)
	}
	modules, err := r.copiedModules(ctx, source, repoDir, target, path.Dir(recipe))
	if err != nil {
		return false, err
	}
	have, err := r.Submodules(repoDir, "")
	if err != nil {
		return false, err
	}
	was, err := r.tree(ctx, repoDir, before, path.Dir(recipe))
	if err == nil && sameModules(have, modules) {
		if is, err := r.tree(ctx, repoDir, target, path.Dir(recipe)); err == nil && is == was && r.SharedSame(ctx, repoDir, repoDir, target) {
			return false, nil
		}
	}
	added, err := r.output(ctx, repoDir, "--literal-pathspecs", "diff", "--no-renames", "--no-ext-diff", "--name-only", "--diff-filter=A", "-z", before, target)
	if err != nil {
		return false, fmt.Errorf("pull: list incoming files: %w", err)
	}
	if err := r.refuseOverwrites(ctx, repoDir, split(added)); err != nil {
		return false, fmt.Errorf("pull %w", err)
	}
	if _, err := r.withModules(ctx, repoDir, modulesDir(source), modules, func() error {
		// --keep refuses rather than discard an edit made in the copy.
		return r.run(ctx, repoDir, "reset", "--quiet", "--keep", target)
	}); err != nil {
		return false, err
	}
	return true, nil
}
