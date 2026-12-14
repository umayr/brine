package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// The agent reports operation error codes and messages to remote callers on a
// failed deploy. That is only safe while every message is a fixed string
// literal and never built from engine, evaluator, file, environment or path
// data. Fail when a call site passes anything else.
func TestOperationErrorMessagesAreLiterals(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no source files", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		literal := func(e ast.Expr) bool {
			b, ok := e.(*ast.BasicLit)
			return ok && b.Kind == token.STRING
		}
		// emitOperationResult forwards the parameters that every emit call site
		// above has already shown to be literals.
		forwarded := func(file string, e ast.Expr) bool {
			id, ok := e.(*ast.Ident)
			return ok && file == "operation.go" && (id.Name == "errorCode" || id.Name == "message")
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				// emit(exit, code, message) in runOperationScoped.
				if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "emit" && name == "operation.go" {
					checked++
					if len(v.Args) != 3 || !literal(v.Args[1]) || !literal(v.Args[2]) {
						t.Errorf("%s: emit must take a literal code and message", fset.Position(v.Pos()))
					}
				}
			case *ast.CompositeLit:
				if sel, ok := v.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "operation" {
						for _, el := range v.Elts {
							kv, ok := el.(*ast.KeyValueExpr)
							if !ok {
								t.Errorf("%s: operation.Error must use keyed fields", fset.Position(v.Pos()))
								continue
							}
							checked++
							if key, _ := kv.Key.(*ast.Ident); key != nil && (key.Name == "Code" || key.Name == "Message") && !literal(kv.Value) && !forwarded(name, kv.Value) {
								t.Errorf("%s: operation.Error %s must be a literal", fset.Position(kv.Pos()), key.Name)
							}
						}
					}
				}
			}
			return true
		})
	}
	if checked < 10 {
		t.Fatalf("scanner matched only %d sites; it no longer finds the call sites", checked)
	}
}
