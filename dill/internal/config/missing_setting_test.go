package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A setting of a template that a stack left out is the stack's file's problem.
func TestTemplateProblemsNameTheStacksFile(t *testing.T) {
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	root := t.TempDir()
	for name, text := range map[string]string{
		"web.pkl":     "open module web\nextends \"dill:schema\"\nhidden appImage: ImageReference\nservices { [\"web\"] { image = appImage } }\n",
		"compose.pkl": "// the blog\namends \"web.pkl\"\nname = \"blog\"\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const want = `"appImage" has no value. Set it in compose.pkl.`
	_, err := (&Confined{Pkl: pkl, Root: root}).Load(context.Background(), filepath.Join(root, "compose.pkl"))
	var failed *EvaluatorError
	if !errors.As(err, &failed) || failed.Error() != want || len(failed.Diagnostics) != 1 ||
		failed.Diagnostics[0] != (Diagnostic{File: "compose.pkl", Line: 2, Message: want}) {
		t.Fatalf("%v %#v", err, failed)
	}

	// A misspelt setting is marked at its own line.
	text := "amends \"web.pkl\"\nappImage = \"nginx\"\nappImge = \"nginx\"\n"
	if err := os.WriteFile(filepath.Join(root, "compose.pkl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = (&Confined{Pkl: pkl, Root: root}).Load(context.Background(), filepath.Join(root, "compose.pkl"))
	if !errors.As(err, &failed) || len(failed.Diagnostics) == 0 || failed.Diagnostics[0].File != "compose.pkl" || failed.Diagnostics[0].Line != 3 {
		t.Fatalf("%v %#v", err, failed)
	}
}
