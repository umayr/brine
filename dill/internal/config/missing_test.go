package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/internal/loader"
)

// An image left out is said in plain words, by the dill program and by a
// long-lived caller alike, with no path in it.
func TestMissingImageIsNamed(t *testing.T) {
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Skip("no pkl:", err)
	}
	schema, err := os.ReadFile("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{
		`services { ["web-app"] { restart = "always" } }`:                          `Service "web-app" has no image. Add one, such as image = "nginx:1.27".`,
		`services { ["web"] { image = "busybox" } }; jobs { ["seed"] {} }`:         `Job "seed" has no image. Add one, such as image = "nginx:1.27".`,
		`services { ["db"] { image = "busybox"; snapshot { save = List("x") } } }`: `Service "db": its snapshot has no image. Add one, such as image = "nginx:1.27".`,
	} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "compose.pkl")
		for name, text := range map[string]string{"dill.pkl": string(schema), "compose.pkl": "amends \"dill.pkl\"\n\nconfig {\n  name = \"app\"\n  engine = \"docker\"\n  " + body + "\n}\n"} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		confined := WithConfinedEvaluation(context.Background(), &Confined{Pkl: pkl, CacheDir: t.TempDir(), Root: root, Variables: map[string]string{}})
		for _, ctx := range []context.Context{context.Background(), confined} {
			if _, err := Load(ctx, path); err == nil || err.Error() != want {
				t.Errorf("got %v\nwant %s", err, want)
			}
		}
	}
}
