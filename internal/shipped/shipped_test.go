// Package shipped checks what the repository ships. It has no code of its own.
package shipped

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/recipes"
)

// Every recipe we ship is valid to Dill: its examples, the catalog's apps and
// the recipes Brine writes from a form.
func TestShippedRecipesEvaluate(t *testing.T) {
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	// Every variable an app reads, so that what depends on one is checked too.
	variables := map[string]string{
		"DILL_VAR_ALLOWED_HOSTS": "apps.example.test",
		"DILL_VAR_BASE_URL":      "https://apps.example.test",
		"DILL_VAR_DOMAIN":        "https://apps.example.test",
		"DILL_VAR_MEDIA":         "/srv/media",
		"DILL_VAR_ROOT_URL":      "https://apps.example.test",
		"DILL_VAR_URL":           "https://apps.example.test",
		"DILL_VAR_WEBHOOK_URL":   "https://apps.example.test",
	}
	check := func(name, root, entrypoint string) {
		t.Run(name, func(t *testing.T) {
			got, err := host.Validate(context.Background(), host.ValidateOptions{PklPath: pkl},
				host.Recipe{Root: root, Entrypoint: entrypoint, Variables: variables}, nil)
			if err != nil || !got.Valid {
				t.Fatal(err, got.Reason, got.Detail)
			}
		})
	}
	// each runs check over the files that pattern finds under dir.
	each := func(dir, pattern string, want int) {
		root, err := filepath.Abs(dir)
		if err != nil {
			t.Fatal(err)
		}
		found, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(found) < want {
			t.Fatalf("%s: found %d of at least %d recipes: %v", dir, len(found), want, err)
		}
		for _, path := range found {
			entrypoint, err := filepath.Rel(root, path)
			if err != nil {
				t.Fatal(err)
			}
			check(filepath.Base(dir)+"/"+entrypoint, root, entrypoint)
		}
	}
	// The examples amend Dill's schema by its path, so Dill's folder is the root.
	each("../../dill", "examples/*/*.pkl", 11)
	each("../../dill", "examples/templates/*/compose.pkl", 2)
	each("../catalog", "apps/*/compose.pkl", 12)

	for _, r := range recipes.All() {
		values := map[string]string{}
		for _, f := range r.Fields {
			values[f.Name] = f.Value()
		}
		files, _, problems := r.Build("my-app", "docker", func(f string) string { return values[f] })
		if len(problems) > 0 {
			t.Fatal(r.ID, problems)
		}
		root := t.TempDir()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		check("recipes/"+r.ID, root, recipes.MainFile)
	}
}
