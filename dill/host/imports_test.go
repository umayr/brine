//go:build linux || darwin

package host_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func TestRecipeImportsFromItsRepository(t *testing.T) {
	options := pklOptions(t)
	top := project(t, map[string]string{
		"shared/base.pkl":     schema,
		"shared/web.pkl":      "import \"names.pkl\"\nimage = names.image\n",
		"shared/names.pkl":    "image = \"busybox\"\n",
		"shared/unused.pkl":   "",
		"shared/token.txt":    "not theirs",
		"apps/a,b/main.pkl":   "amends \"../../shared/base.pkl\"\nimport \"../../shared/web.pkl\"\nimport \"own.pkl\"\nconfig { services { [own.name] { image = web.image + read(\"tag.txt\").text } } }",
		"apps/a,b/own.pkl":    "name = \"web\"\n",
		"apps/a,b/tag.txt":    ":1",
		"apps/a,b/reads.pkl":  "amends \"../../shared/base.pkl\"\nconfig { services { [\"web\"] { image = read(\"../../shared/token.txt\").text } } }",
		"apps/a,b/broken.pkl": "amends \"../../shared/base.pkl\"\nimport \"../../shared/gone.pkl\"\nconfig {}",
	})
	recipe := host.Recipe{Root: filepath.Join(top, "apps/a,b"), Repository: top, Entrypoint: "main.pkl"}
	if got, err := host.Validate(t.Context(), options, recipe, nil); err != nil || !got.Valid {
		t.Fatal(got, err)
	}
	want := []string{"../../shared/base.pkl", "../../shared/names.pkl", "../../shared/web.pkl", "own.pkl"}
	if got, err := host.Imports(t.Context(), options, recipe); err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}

	reads := recipe
	reads.Entrypoint = "reads.pkl"
	if got, err := host.Validate(t.Context(), options, reads, nil); err != nil || got.Valid || strings.Contains(got.Detail, "not theirs") || !strings.Contains(got.Detail, "only import .pkl files") {
		t.Fatal("read a file that is not its own:", got, err)
	}
	broken := recipe
	broken.Entrypoint = "broken.pkl"
	if got, err := host.Imports(t.Context(), options, broken); err == nil {
		t.Fatal("a module that is not there:", got)
	}
	alone := recipe
	alone.Repository = ""
	if got, err := host.Validate(t.Context(), options, alone, nil); err != nil || got.Valid {
		t.Fatal("imported from outside Root:", got, err)
	}
	elsewhere := recipe
	elsewhere.Repository = t.TempDir()
	if _, err := host.Validate(t.Context(), options, elsewhere, nil); err == nil {
		t.Fatal("Root is not in Repository")
	}
}
