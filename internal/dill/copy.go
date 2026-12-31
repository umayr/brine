package dill

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/store"
)

// Limits on the private copy of a stack's folder. A check reads Pkl and the
// files it names; a folder bound into a container can hold far more.
const (
	copyMaxFile    = 4 << 20
	copyMaxBytes   = 16 << 20
	copyMaxFiles   = 4000
	copyMaxEntries = 20000
)

// Copy is what a check of one stack evaluates: a private copy of the folder of
// a recipe, with the stack's name and variables as they were when it was made.
// Take it under the stack's lock and release the lock before evaluating it:
// nothing about the stack is read again, and nothing is written in its folder.
type Copy struct {
	runner *Runner
	temp   string // removed by Close
	root   string // the copy of the folder, symlinks resolved
	// repository is the one the folder is in, if any, and top the folder that
	// stands in for it around root.
	repository *Repository
	top        string
	folder     string // the folder that was copied
	file       string // the recipe's name in it
	id         store.StackID
	stack      string
	variables  map[string]string
	// partial says that some files were left out.
	partial bool
	memory  uint64 // host.ValidateOptions.MemoryLimit
}

// Copy copies the folder of the recipe at pklPath, unless the stack's source is
// held. Close removes the copy.
func (r *Runner) Copy(ctx context.Context, pklPath string) (*Copy, error) {
	c, err := r.copy(ctx, pklPath)
	if err != nil || r.Held == nil {
		return c, err
	}
	// Asked once the files are read, so that these are the ones it is about.
	if err := r.Held(c.id); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (r *Runner) copy(ctx context.Context, pklPath string) (*Copy, error) {
	if err := r.checkSource(pklPath); err != nil {
		return nil, err
	}
	if r.InProcess == nil {
		return nil, errNoHostPackage
	}
	id, stack, variables, err := r.stackOf(pklPath)
	if err != nil {
		return nil, err
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(pklPath))
	if err != nil {
		return nil, errors.New("the stack's folder cannot be read")
	}
	var repository *Repository
	if r.Repository != nil {
		if repository, err = r.Repository(ctx, id); err != nil {
			return nil, errNoModules
		}
	}
	temp, err := os.MkdirTemp("", "brine-check-*")
	if err != nil {
		return nil, errors.New("the stack's files could not be copied for checking")
	}
	c := &Copy{runner: r, temp: temp, folder: folder, file: filepath.Base(pklPath), id: id, stack: stack, variables: variables, repository: repository}
	if c.top, err = filepath.EvalSymlinks(temp); err == nil {
		// Under the folder's own name, which Pkl and Dill may show. A stack's own
		// folder is named by its ID, so the stack's name stands for it.
		base := filepath.Base(folder)
		if base == string(id) {
			base = stack
		}
		c.root = filepath.Join(c.top, base)
		if repository != nil {
			c.root = filepath.Join(c.top, filepath.FromSlash(repository.Folder))
		}
		c.partial, err = copyFolder(folder, c.root)
	}
	if err != nil {
		c.Close()
		return nil, errors.New("the stack's files could not be copied for checking")
	}
	return c, nil
}

// KeepVariables leaves the check only the variables that keep names, as the
// recipe reads them from the environment.
func (c *Copy) KeepVariables(keep func(name string) bool) {
	c.variables = maps.Clone(c.variables)
	maps.DeleteFunc(c.variables, func(name, _ string) bool { return !keep(name) })
}

// Replace makes text what the copy holds for the file beside the recipe, or
// removes the file.
func (c *Copy) Replace(name, text string, remove bool) error {
	at := filepath.Join(c.root, filepath.Base(name))
	err := os.Remove(at) // first, as it may be a link
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil && !remove {
		err = os.WriteFile(at, []byte(text), 0o600)
	}
	if err != nil {
		return errors.New("the stack's files could not be copied for checking")
	}
	return nil
}

// Check makes the file beside the recipe the one that is checked.
func (c *Copy) Check(name string) { c.file = filepath.Base(name) }

// Close removes the copy.
func (c *Copy) Close() { _ = os.RemoveAll(c.temp) }

// copyFolder copies from into to, reading through from so that no link leads
// outside it. Pkl files go first, so that the limits leave out other files.
func copyFolder(from, to string) (partial bool, err error) {
	source, err := os.OpenRoot(from)
	if err != nil {
		return false, err
	}
	defer source.Close()
	if err := os.MkdirAll(to, 0o700); err != nil {
		return false, err
	}
	var modules, others []string
	seen := 0
	err = fs.WalkDir(source.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if name == "." {
			return walkErr
		}
		if seen++; seen > copyMaxEntries {
			partial = true
			return fs.SkipAll
		}
		if walkErr != nil {
			partial = true
			return nil
		}
		switch {
		case entry.IsDir():
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
		case strings.HasSuffix(name, ".pkl") || strings.HasPrefix(path.Base(name), "PklProject"):
			modules = append(modules, name)
		default:
			others = append(others, name)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	var files int
	var size int64
	for _, name := range slices.Concat(modules, others) {
		if files++; files > copyMaxFiles {
			return true, nil
		}
		target := filepath.Join(to, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return false, err
		}
		info, err := source.Lstat(name)
		if err != nil {
			partial = true
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			link, err := source.Readlink(name)
			if err != nil {
				partial = true
				continue
			}
			// A link into the folder points into the copy; one that leads out
			// stays as it is, and Pkl refuses to follow it.
			if filepath.IsAbs(link) {
				if inside, err := filepath.Rel(from, link); err == nil && filepath.IsLocal(inside) {
					if link, err = filepath.Rel(filepath.Dir(target), filepath.Join(to, inside)); err != nil {
						return false, err
					}
				}
			}
			if err := os.Symlink(link, target); err != nil {
				return false, err
			}
			continue
		}
		if !info.Mode().IsRegular() || info.Size() > copyMaxFile || size+info.Size() > copyMaxBytes {
			partial = true
			continue
		}
		written, err := copyFile(source, name, target)
		if err != nil {
			partial = true
			continue
		}
		size += written
	}
	return partial, nil
}

func copyFile(source *os.Root, name, target string) (int64, error) {
	in, err := source.Open(name)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(out, io.LimitReader(in, copyMaxFile+1))
	if err = errors.Join(err, out.Close()); err == nil && written > copyMaxFile {
		err = errors.New("file grew while it was copied")
	}
	if err != nil {
		_ = os.Remove(target)
		return 0, err
	}
	return written, nil
}

const partialNote = "\nNot every file in the stack's folder was copied for this check, because some are too large or cannot be read. That may be why."

// Validate checks the copied recipe, or text in its place, and answers as
// [Runner.Validate] does.
func (c *Copy) Validate(ctx context.Context, text *string) error {
	result, err := c.evaluate(ctx, text)
	if err != nil {
		return err
	}
	_, err = answer(result, c.folder)
	err = c.explained(err)
	if err == nil || !c.partial {
		return err
	}
	if evaluation, ok := errors.AsType[*EvaluatorError](err); ok {
		return &EvaluatorError{Message: evaluation.Message + partialNote, Diagnostics: evaluation.Diagnostics}
	}
	return errors.New(err.Error() + partialNote)
}
