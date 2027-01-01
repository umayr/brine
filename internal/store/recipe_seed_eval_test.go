package store_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// Each building block is inserted into a recipe, where the schema takes it, and
// is already as pkl format writes it.
func TestStarterBlocksAreValid(t *testing.T) {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	schema, err := filepath.Abs("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	library, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	all, err := library.List()
	if err != nil || len(all) != 6 {
		t.Fatal(len(all), err)
	}
	in := func(body, by string) string { return by + strings.ReplaceAll(body, "\n", "\n"+by) }
	for _, item := range all {
		block, err := library.Get(item.Slug)
		if err != nil {
			t.Fatal(err)
		}
		// A block is a service, or a part of one.
		body := "services {\n" + in(block.Body, "  ") + "\n}\n"
		if !strings.HasPrefix(block.Body, "[") {
			body = "services {\n  [\"web\"] {\n    image = \"nginx\"\n" + in(block.Body, "    ") + "\n  }\n}\n"
		}
		if strings.Contains(block.Body, `volume = "`) {
			body += "volumes {\n  [\"pgdata\"] {}\n  [\"redisdata\"] {}\n}\n"
		}
		if strings.Contains(block.Body, `/run/secrets/`) {
			body += "secrets {\n  \"postgres-password\"\n}\n"
		}
		file := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(file, []byte("amends \""+schema+"\"\n\nname = \"app\"\n\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(pkl, "eval", file).CombinedOutput(); err != nil {
			t.Errorf("%s: %s", item.Slug, out)
		}
		if out, err := exec.Command(pkl, "format", "--diff-name-only", file).CombinedOutput(); err != nil {
			text, _ := exec.Command(pkl, "format", file).CombinedOutput()
			t.Errorf("%s is not formatted: %s%s", item.Slug, out, text)
		}
	}
}
