package repos

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/pkl"
)

// The bounds of one search.
const (
	maxEntries    = 20000
	maxFound      = 200
	maxDepth      = 8
	maxRecipeSize = 256 << 10
)

// recipeNames are the files that make a folder a stack, the first one first.
var recipeNames = []string{"compose.pkl", "main.pkl"}

// Folder is a folder of a repository that holds a recipe.
type Folder struct {
	Path string `json:"path"` // from the top of the repository; empty is the top
	File string `json:"file"`
}

var (
	errStop     = errors.New("enough")
	errNoFolder = errors.New("the repository has no such folder")
)

// search lists the folders under folder of the checkout at dir that hold a file
// amending Dill's schema, also through templates of the repository. It reads
// those files and evaluates nothing. Links are neither followed nor read, nor are
// submodules. partial says what it left out.
func (s *Service) search(dir, folder string) (found []Folder, partial string, err error) {
	modules, err := s.git.Submodules(dir, "")
	if err != nil {
		return nil, "", err
	}
	submodule := map[string]bool{}
	for _, m := range modules {
		submodule[m.Path] = true
		if strings.HasPrefix(folder+"/", m.Path+"/") {
			return nil, "", errNoFolder
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", errors.New("the checkout cannot be read")
	}
	defer root.Close()
	start := "."
	if folder != "" {
		if err := plainPath(root, folder); err != nil {
			return nil, "", errNoFolder
		}
		start = folder
	}
	entries, skipped := 0, 0
	err = fs.WalkDir(root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entries++; entries > maxEntries {
			partial = fmt.Sprintf("only the first %d files and folders were searched", maxEntries)
			return errStop
		}
		if d.IsDir() {
			if d.Name() == ".git" || submodule[p] || strings.Count(p, "/") >= maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !slices.Contains(recipeNames, d.Name()) || !d.Type().IsRegular() {
			return nil
		}
		amends, large := amendsDill(root, p, submodule)
		if large {
			skipped++
		}
		if !amends {
			return nil
		}
		at := path.Dir(p)
		if at == "." {
			at = ""
		}
		if i := slices.IndexFunc(found, func(f Folder) bool { return f.Path == at }); i >= 0 {
			if d.Name() == recipeNames[0] {
				found[i].File = d.Name()
			}
			return nil
		}
		if len(found) == maxFound {
			partial = fmt.Sprintf("only the first %d stacks are listed", maxFound)
			return errStop
		}
		found = append(found, Folder{at, d.Name()})
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, "", errors.New("the checkout cannot be searched")
	}
	if skipped > 0 && partial == "" {
		partial = fmt.Sprintf("%d recipe files over %d KiB were not read", skipped, maxRecipeSize>>10)
	}
	slices.SortFunc(found, func(a, b Folder) int { return strings.Compare(a.Path, b.Path) })
	return found, partial, nil
}

// plainPath reports an error unless name is there and no part of it is a link.
func plainPath(root *os.Root, name string) error {
	at := ""
	for _, part := range strings.Split(name, "/") {
		at = path.Join(at, part)
		info, err := root.Lstat(at)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fs.ErrNotExist
		}
	}
	return nil
}

func amendsDill(root *os.Root, name string, submodule map[string]bool) (amends, large bool) {
	amends = pkl.AmendsDill(name, func(file string) (string, error) {
		for at := range submodule {
			if strings.HasPrefix(file, at+"/") {
				return "", fs.ErrNotExist
			}
		}
		if err := plainPath(root, file); err != nil {
			return "", err
		}
		if info, err := root.Lstat(file); err != nil || !info.Mode().IsRegular() {
			return "", fs.ErrNotExist
		}
		f, err := root.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxRecipeSize+1))
		if len(data) > maxRecipeSize {
			large = true
			return "", errStop
		}
		return string(data), err
	})
	return amends, large
}
