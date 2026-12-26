package logger

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Evidence for #16 (logs at every level). Every logger call in the module may
// carry only these structured keys. They hold names, identifiers, endpoints and
// error text; none of them is an environment value, label value or secret.
// "type" and "trace" are a recovered panic's type and stack, never its value.
// A new key, or a message built at run time, fails this test so the call site
// is reviewed for configuration-derived data before it ships.
var allowedKeys = map[string]bool{
	"err": true, "socket": true, "stack": true, "name": true, "service": true, "image": true,
	"dep": true, "dependency": true, "status": true, "id": true, "services": true, "engine": true,
	"version": true, "to": true, "path": true, "hint": true, "type": true, "trace": true,
}

func TestLoggerCallSitesCarryNoConfigurationValues(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	calls := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".worktree" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		name := ""
		for _, imp := range file.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "github.com/umayr/brine/dill/internal/log" {
				name = "logger"
				if imp.Name != nil {
					name = imp.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != name || !map[string]bool{"Debug": true, "Info": true, "Warn": true, "Error": true}[sel.Sel.Name] {
				return true
			}
			calls++
			where := fset.Position(call.Pos()).String()
			if len(call.Args) == 0 {
				t.Errorf("%s: no message", where)
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
				t.Errorf("%s: log message is not a string literal", where)
			}
			for i := 1; i < len(call.Args); i += 2 {
				lit, ok := call.Args[i].(*ast.BasicLit)
				key := ""
				if ok && lit.Kind == token.STRING {
					key, _ = strconv.Unquote(lit.Value)
				}
				if !allowedKeys[key] {
					t.Errorf("%s: log key %q is not on the reviewed list", where, key)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 20 {
		t.Fatalf("found only %d logger calls; the scan is not reaching the module", calls)
	}
	keys := make([]string, 0, len(allowedKeys))
	for k := range allowedKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t.Logf("scanned %d logger calls; reviewed keys: %s", calls, strings.Join(keys, ", "))
}
