package config

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/loader"
	"github.com/umayr/brine/dill/internal/schema"
)

const oneService = "\nname = \"app\"; engine = \"docker\"; services { [\"web\"] { image = \"busybox\"; restart = \"no\" } }\n"

func amending(version string) string {
	return `amends "package://pkg.ushd.ca/dill@` + version + `#/dill.pkl"` + "\n"
}

// confinedIn is an evaluation of the files in a folder of their own.
func confinedIn(t *testing.T, files map[string]string) *Confined {
	t.Helper()
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Skip("no pkl:", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Confined{Pkl: pkl, Root: root, Variables: map[string]string{}}
}

func TestOwnSchemaIsUsed(t *testing.T) {
	schema.UseRelease("Brine", "v0.45.0")
	t.Cleanup(func() { schema.UseRelease("Dill", "") })
	for name, files := range map[string]map[string]string{
		"oldest": {"compose.pkl": amending("0.43.0") + oneService},
		"patch":  {"compose.pkl": amending("0.44.7") + oneService},
		"own":    {"compose.pkl": amending("0.45.0") + oneService},
		"pinned": {"compose.pkl": amending("0.44.0::sha256:00") + oneService},
		// The entrypoint names no version, and the files it is built on name two.
		"base": {"compose.pkl": "amends \"base.pkl\"\nimport \"other.pkl\"\nservices { [\"web\"] { image = other.image; restart = \"no\" } }\n",
			"base.pkl":  amending("0.43.0"),
			"other.pkl": "import \"package://pkg.ushd.ca/dill@0.44.0#/helpers.pkl\" as dill\nimage = (dill.restic) { address = \"/repo\"; image = \"busybox\" }.image\n"},
		"project": {"compose.pkl": "amends \"@dill/dill.pkl\"\n" + oneService,
			"PklProject":           "amends \"pkl:Project\"\ndependencies { [\"dill\"] { uri = \"package://pkg.ushd.ca/dill@0.44.0\" } }\n",
			"PklProject.deps.json": `{"schemaVersion":1,"resolvedDependencies":{"package://pkg.ushd.ca/dill@0":{"type":"remote","uri":"projectpackage://pkg.ushd.ca/dill@0.44.0","checksums":{"sha256":"00"}}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := confinedIn(t, files)
			cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
			if err != nil || cfg.Services["web"] == nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSchemaVersionsThatAreRefused(t *testing.T) {
	schema.UseRelease("Brine", "v0.43.0")
	t.Cleanup(func() { schema.UseRelease("Dill", "") })
	for version, want := range map[string]string{
		"9.9.9":  "Written for Dill 9.9.9. This is 0.43: upgrade Brine.",
		"0.44.0": "Written for Dill 0.44. This is 0.43: upgrade Brine.",
		"0.42.0": "Written for Dill 0.42. This one reads 0.43 and later, which write recipes another way: change that to 0.43.0 and rewrite the rest as the recipe reference shows.",
	} {
		c := confinedIn(t, map[string]string{"compose.pkl": amending(version) + oneService})
		_, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
		var failed *EvaluatorError
		if !errors.As(err, &failed) || !strings.Contains(err.Error(), want) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0] != (Diagnostic{File: "compose.pkl", Line: 1, Message: want}) {
			t.Errorf("%s: %v", version, err)
		}
	}
}

// The expected results are what Dill made of these two recipes before the form
// they are written in now, which between them use every field: with the same
// values, config hashes and down-hook labels, no container of a stack changes
// because its recipe was rewritten. Correct the schema when this fails, not the
// files.
func TestRewrittenRecipesMeanTheSame(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"every-field", "the-rest"} {
		t.Run(name, func(t *testing.T) {
			recipe, err := os.ReadFile("testdata/recorded/" + name + ".pkl")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/recorded/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			c := confinedIn(t, map[string]string{"compose.pkl": string(recipe)})
			// Relative bind sources are part of a hash, so they need a folder
			// that is the same on every run.
			c.BindBase = "/srv/stack"
			cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
			if err != nil {
				t.Fatal(err)
			}
			if got := resultOf(t, cfg); got != string(want) {
				t.Errorf("the configuration, a hash or a label changed:\n%s", got)
			}
		})
	}
}

// resultOf is a configuration, the config hashes of its services and their
// down-hook labels. Secrets are left out of the hashes: theirs need the values.
func resultOf(t *testing.T, cfg *DillConfig) string {
	t.Helper()
	hashes, labels := map[string]string{}, ""
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		digest, err := DownHookDigest(cfg, name)
		if err != nil {
			t.Fatal(err)
		}
		if digest != "" {
			labels += DownHookLabel + " of " + name + ": " + digest + "\n"
		}
		service := cfg.Services[name]
		service.Secrets = nil
		if hashes[name], err = ServiceConfigHash(cfg.Name, name, service); err != nil {
			t.Fatal(err)
		}
	}
	sums, err := json.MarshalIndent(hashes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n" + string(sums) + "\n" + labels
}
