package dill

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Brine uses Dill through its host package only, and Dill uses nothing of
// Brine, so that it works without it. The compiler already keeps Brine out of
// dill/internal; this also covers a new package elsewhere in dill/, and every
// file whatever its build tags.
func TestBrineAndDillMeetAtHostOnly(t *testing.T) {
	const module, root = "github.com/umayr/brine/", "../.."
	brineFiles, dillFiles, hostImports := 0, 0, 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		inDill := strings.HasPrefix(filepath.ToSlash(name), "dill/")
		if inDill {
			dillFiles++
		} else {
			brineFiles++
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			imported, ours := strings.CutPrefix(imported, module)
			if !ours {
				continue
			}
			ofDill := strings.HasPrefix(imported+"/", "dill/")
			switch {
			case inDill && !ofDill:
				t.Errorf("%s: Dill imports %s of Brine", name, imported)
			case !inDill && ofDill && imported != "dill/host":
				t.Errorf("%s: Brine imports %s; it may use dill/host only", name, imported)
			case !inDill && ofDill:
				hostImports++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if brineFiles == 0 || dillFiles == 0 || hostImports == 0 {
		t.Fatalf("read %d files of Brine and %d of Dill, with %d imports of dill/host", brineFiles, dillFiles, hostImports)
	}
}
