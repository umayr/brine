package config

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/loader"
)

// A recipe that would use all memory ends at its limit, and says so; one that
// does not is not in its way.
func TestConfinedMemoryLimit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux keeps to the limit")
	}
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	load := func(body string) error {
		path := filepath.Join(dir, "compose.pkl")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := Load(WithConfinedEvaluation(ctx, &Confined{Pkl: pkl, CacheDir: dir, Root: dir, MemoryLimit: 512 << 20}), path)
		return err
	}
	recipe := func(image string) string {
		return "output { renderer = new JsonRenderer {} }\nconfig = new Dynamic {\n  name = \"app\"\n  engine = \"docker\"\n  services = new Mapping { [\"web\"] = new Dynamic { image = " + image + " } }\n}\n"
	}
	if err := load(recipe(`"busybox"`)); err != nil {
		t.Fatal(err)
	}
	for name, image := range map[string]string{
		"list": `IntSeq(0, 200000000).toList().map((i) -> "x\(i)").length.toString()`,
		"text": `IntSeq(0, 40).toList().fold("x", (a, i) -> a + a).length.toString()`,
	} {
		started := time.Now()
		if err := load(recipe(image)); err == nil || !strings.Contains(err.Error(), "more than the 512 MB of memory") {
			t.Errorf("%s: after %s: %v", name, time.Since(started), err)
		}
	}
}
