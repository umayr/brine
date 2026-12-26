package config

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/loader"
	"github.com/umayr/brine/dill/internal/schema"
)

const oneService = "\nconfig { name = \"app\"; engine = \"docker\"; services { [\"web\"] { image = \"busybox\" } } }\n"

func amending(version string) string {
	return `amends "package://pkg.ushd.ca/dill@` + version + `#/dill.pkl"` + "\n"
}

// confinedIn is an evaluation of the files in a folder of their own, with no
// network and with a package cache that holds other packages as Dill's schema.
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
	cache := t.TempDir()
	for _, version := range []string{"0.32.0", "0.33.0", "0.34.0", "9.9.9"} {
		name := "dill@" + version
		folder := filepath.Join(cache, "package-2", "pkg.ushd.ca", name)
		if err := errors.Join(os.MkdirAll(folder, 0o755),
			os.WriteFile(filepath.Join(folder, name+".json"), []byte("{}"), 0o444),
			os.WriteFile(filepath.Join(folder, name+".zip"), []byte("another package"), 0o444)); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Confined{Pkl: pkl, CacheDir: cache, Root: root, Variables: map[string]string{}, NoNetwork: true}
}

func TestOwnSchemaIsUsed(t *testing.T) {
	schema.UseRelease("Brine", "v0.43.0")
	t.Cleanup(func() { schema.UseRelease("Dill", "") })
	for name, files := range map[string]map[string]string{
		"oldest": {"compose.pkl": amending("0.33.0") + oneService},
		"patch":  {"compose.pkl": amending("0.34.7") + oneService},
		"own":    {"compose.pkl": amending("0.43.0") + oneService},
		"pinned": {"compose.pkl": amending("0.40.0::sha256:00") + oneService},
		// The entrypoint names no version, and the files it is built on name two.
		"base": {"compose.pkl": "amends \"base.pkl\"\nimport \"other.pkl\"\nconfig { services { [\"web\"] { image = other.image } } }\n",
			"base.pkl":  amending("0.33.0"),
			"other.pkl": "import \"package://pkg.ushd.ca/dill@0.34.0#/restic.pkl\"\nimage = (restic) { address = \"/repo\"; image = \"busybox\" }.image\n"},
		"project": {"compose.pkl": "amends \"@dill/dill.pkl\"\n" + oneService,
			"PklProject":           "amends \"pkl:Project\"\ndependencies { [\"dill\"] { uri = \"package://pkg.ushd.ca/dill@0.34.0\" } }\n",
			"PklProject.deps.json": `{"schemaVersion":1,"resolvedDependencies":{"package://pkg.ushd.ca/dill@0":{"type":"remote","uri":"projectpackage://pkg.ushd.ca/dill@0.34.0","checksums":{"sha256":"00"}}}}`},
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
		"0.32.0": "Written for Dill 0.32. This one reads 0.33 and later: change the first line to dill@0.43.0 and check the plan.",
	} {
		c := confinedIn(t, map[string]string{"compose.pkl": amending(version) + oneService})
		_, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
		var failed *EvaluatorError
		if !errors.As(err, &failed) || !strings.Contains(err.Error(), want) || len(failed.Diagnostics) != 1 || failed.Diagnostics[0] != (Diagnostic{File: "compose.pkl", Line: 1, Message: want}) {
			t.Errorf("%s: %v", version, err)
		}
	}
}

// A stack deployed from a recipe for the oldest version must not change, nor be
// recreated, because Dill was upgraded. The expected result is what 0.33.0 made
// of the recipe: correct the schema when this fails, not the file.
func TestOldRecipeMeansTheSame(t *testing.T) {
	recipe, err := os.ReadFile("testdata/written-for-0.33.pkl")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/written-for-0.33.json")
	if err != nil {
		t.Fatal(err)
	}
	c := confinedIn(t, map[string]string{"compose.pkl": string(recipe)})
	cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	if got := resultOf(t, cfg); got != string(want) {
		t.Errorf("the configuration or a hash changed:\n%s", got)
	}
}

// resultOf is a configuration and the hashes of its services. Secrets are left
// out of the hashes: theirs need the values.
func resultOf(t *testing.T, cfg *DillConfig) string {
	t.Helper()
	hashes := map[string]string{}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	for name, service := range cfg.Services {
		service.Secrets = nil
		if hashes[name], err = ServiceConfigHash(cfg.Name, name, service); err != nil {
			t.Fatal(err)
		}
	}
	sums, err := json.MarshalIndent(hashes, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n" + string(sums) + "\n"
}
