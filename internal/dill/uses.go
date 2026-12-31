package dill

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/store"
)

// Uses is who uses the files of a stack's recipe: names only, relative to the
// folder of the recipe. It says who does use a file, never that nobody does: a
// recipe may also read one, which neither field lists.
type Uses struct {
	Binds []host.ProjectBind
	// Imports are the modules it imports, directly or through others. They are
	// not listed for a recipe that has no other module beside it.
	Imports []string
}

// ErrStillUnevaluated answers for a recipe that did not evaluate before, with
// everything that was evaluated the same since.
var ErrStillUnevaluated = errors.New("the recipe still does not evaluate")

// usesCache keeps the last answer for each stack, with the digest of everything
// that was evaluated for it, so that the same is not evaluated again.
type usesCache struct {
	mu sync.Mutex
	by map[store.StackID]cachedUses
	// one is taken by whoever evaluates: opening tabs starts one Pkl at a time.
	one chan struct{}
}

type cachedUses struct {
	digest [sha256.Size]byte
	uses   Uses
	failed bool
}

// kept is the answer for the stack, if it is of digest.
func (u *usesCache) kept(id store.StackID, digest [sha256.Size]byte) (Uses, error, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	last, ok := u.by[id]
	switch {
	case !ok || last.digest != digest:
		return Uses{}, nil, false
	case last.failed:
		return Uses{}, ErrStillUnevaluated, true
	}
	return last.uses, nil, true
}

func (u *usesCache) keep(id store.StackID, answer cachedUses) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.by == nil {
		u.by = map[store.StackID]cachedUses{}
	}
	u.by[id] = answer
}

// turn waits until no one else evaluates, or ctx ends. done gives the turn up.
func (u *usesCache) turn(ctx context.Context) (done func(), err error) {
	u.mu.Lock()
	if u.one == nil {
		u.one = make(chan struct{}, 1)
	}
	one := u.one
	u.mu.Unlock()
	select {
	case one <- struct{}{}:
		return func() { <-one }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ForgetUses drops what [Copy.Uses] keeps of a stack that was deleted.
func (r *Runner) ForgetUses(id store.StackID) {
	r.used.mu.Lock()
	defer r.used.mu.Unlock()
	delete(r.used.by, id)
}

// Uses evaluates the copied recipe and says who uses its files. An error means
// that this is not known.
func (c *Copy) Uses(ctx context.Context) (Uses, error) {
	recipe, err := c.recipe(ctx, nil)
	if err != nil {
		return Uses{}, err
	}
	digest, err := c.digest()
	if err != nil {
		return Uses{}, errors.New("the copied files cannot be read")
	}
	cache := &c.runner.used
	if uses, err, ok := cache.kept(c.id, digest); ok {
		return uses, err
	}
	done, err := cache.turn(ctx)
	if err != nil {
		return Uses{}, err
	}
	defer done()
	// Whoever had the turn may have asked for the same.
	if uses, err, ok := cache.kept(c.id, digest); ok {
		return uses, err
	}
	options := *c.runner.InProcess
	options.Stack, options.MemoryLimit = c.stack, c.memory
	result, err := host.Validate(ctx, options, recipe, nil)
	if err != nil {
		return Uses{}, inFolder(err, c.root, c.folder)
	}
	answered := cachedUses{digest: digest}
	switch {
	case result.Valid:
		answered.uses.Binds = result.Binds
		if c.hasModules() {
			if answered.uses.Imports, err = host.Imports(ctx, options, recipe); err != nil {
				return Uses{}, inFolder(err, c.root, c.folder)
			}
		}
	case result.Reason == host.ReasonEvaluationFailed || result.Reason == host.ReasonInvalidConfig:
		// The same files fail the same way.
		answered.failed = true
	default:
		return Uses{}, errors.New("the recipe cannot be evaluated now")
	}
	cache.keep(c.id, answered)
	if answered.failed {
		return Uses{}, errors.New("the recipe does not evaluate")
	}
	return answered.uses, nil
}

// hasModules is whether the copy holds a module besides the recipe.
func (c *Copy) hasModules() bool {
	found := false
	_ = filepath.WalkDir(c.root, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && path.Ext(name) == ".pkl" && name != filepath.Join(c.root, c.file) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// digest is of everything an evaluation of the copy can see: its files, with the
// repository's modules that were added to them, and the variables.
func (c *Copy) digest() ([sha256.Size]byte, error) {
	sum := sha256.New()
	// Each part has its length before it, so that no two lists write the same.
	part := func(text string) { fmt.Fprintf(sum, "%d:%s", len(text), text) }
	part(c.stack)
	part(c.file)
	for _, name := range slices.Sorted(maps.Keys(c.variables)) {
		part(name)
		part(c.variables[name])
	}
	err := filepath.WalkDir(c.top, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		part(strings.TrimPrefix(name, c.top))
		if entry.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(name)
			part(link)
			return err
		}
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		content := sha256.New()
		_, err = io.Copy(content, file)
		part(string(content.Sum(nil)))
		return err
	})
	return [sha256.Size]byte(sum.Sum(nil)), err
}
