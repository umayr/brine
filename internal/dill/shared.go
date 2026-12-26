package dill

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/dill/host"
)

// Repository is the Git repository a stack's folder is in.
type Repository struct {
	Folder string // the stack's, in it
	// Write puts the .pkl files that Git tracks elsewhere in it into the folder
	// dest, as they are at the stack's commit.
	Write func(ctx context.Context, dest string) error
}

// LeavesFolder reports whether the text of a module may import from a folder
// above its own. Pkl has no other use for two dots.
func LeavesFolder(text string) bool { return strings.Contains(text, "..") }

var errNoModules = errors.New("the Pkl files of the stack's repository could not be read")

// recipe is what the copy has Dill read. If one of its modules, or text, may
// import from the rest of the stack's repository, that is there for it.
func (c *Copy) recipe(ctx context.Context, text *string) (host.Recipe, error) {
	recipe := host.Recipe{Root: c.root, Entrypoint: c.file, Variables: c.variables}
	if c.repository == nil {
		return recipe, nil
	}
	leaves := text != nil && LeavesFolder(*text)
	err := filepath.WalkDir(c.root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || leaves || !entry.Type().IsRegular() || path.Ext(name) != ".pkl" {
			return err
		}
		content, err := os.ReadFile(name)
		leaves = LeavesFolder(string(content))
		return err
	})
	if err != nil {
		return recipe, errNoModules
	}
	if leaves {
		recipe.Repository = c.top
		if err := c.repository.Write(ctx, c.top); err != nil {
			return recipe, errNoModules
		}
	}
	return recipe, nil
}

// Shared are the modules that the recipe at pklPath imports from its Git
// repository, outside its own folder, by their path in the repository. It
// evaluates nothing, so it may be asked of source that is held.
func (r *Runner) Shared(ctx context.Context, pklPath string) (map[string][]byte, error) {
	c, err := r.copy(ctx, pklPath)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	recipe, err := c.recipe(ctx, nil)
	if err != nil || recipe.Repository == "" {
		return nil, err
	}
	files, err := host.Imports(ctx, *r.InProcess, recipe)
	if err != nil {
		return nil, c.explained(inFolder(err, c.root, c.folder))
	}
	modules := map[string][]byte{}
	for _, file := range files {
		if filepath.IsLocal(file) {
			continue
		}
		name := path.Join(c.repository.Folder, file)
		if modules[name], err = os.ReadFile(filepath.Join(c.top, filepath.FromSlash(name))); err != nil {
			return nil, errNoModules
		}
	}
	return modules, nil
}

// explained adds to Pkl's word that a module is not there what a recipe from Git
// may import.
func (c *Copy) explained(err error) error {
	if c.repository == nil || err == nil || !strings.Contains(err.Error(), "Cannot find module") {
		return err
	}
	const note = "\nFrom outside its folder a stack can import only .pkl files that Git tracks in its own repository, not links or the files of submodules."
	var evaluation *EvaluatorError
	if errors.As(err, &evaluation) {
		return &EvaluatorError{Message: evaluation.Message + note, Diagnostics: evaluation.Diagnostics}
	}
	return errors.New(err.Error() + note)
}
