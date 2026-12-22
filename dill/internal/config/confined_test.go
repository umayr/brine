package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/loader"
)

// What a project confined to its directory may and may not read.
func TestConfinedProjectCannotLeaveItsRoot(t *testing.T) {
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(base, "project")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const outside = "SENTINEL-outside-the-root"
	write(filepath.Join(base, "private.txt"), outside)
	write(filepath.Join(base, "private.pkl"), `value = "`+outside+`"`)
	write(filepath.Join(stage, "lib", "flags.pkl"), `value = "inside"`)
	write(filepath.Join(stage, "lib", "image.txt"), "busybox")
	entry := filepath.Join(stage, "app", "compose.pkl")
	evaluate := func(imports, image string) (*DillConfig, error) {
		write(entry, imports+"\noutput { renderer = new JsonRenderer {} }\nconfig = new Dynamic {\n  name = \"app\"\n  engine = \"docker\"\n  services = new Mapping { [\"web\"] = new Dynamic { image = "+image+" } }\n}\n")
		ctx := WithConfinedEvaluation(context.Background(), &Confined{Pkl: pkl, CacheDir: filepath.Join(base, "cache"), Root: stage, Variables: map[string]string{}})
		return Load(ctx, entry)
	}

	cfg, err := evaluate(`import "../lib/flags.pkl"`, `if (flags.value == "inside") read("../lib/image.txt").text else "wrong"`)
	if err != nil || cfg.Services["web"].Image != "busybox" {
		t.Fatal("project-relative import and read refused", err)
	}
	link := filepath.Join(stage, "app", "link.txt")
	if err := os.Symlink(filepath.Join(base, "private.txt"), link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ imports, image string }{
		{"", `read("file:` + base + `/private.txt").text`},
		{"", `read("../../private.txt").text`},
		{"", `read("link.txt").text`},
		{"", `read("file:/etc/hostname").text`},
		{`import "../../private.pkl"`, `private.value`},
		{`import "file:` + base + `/private.pkl"`, `private.value`},
	} {
		if _, err := evaluate(tc.imports, tc.image); err == nil || !strings.Contains(err.Error(), "root-dir") || strings.Contains(err.Error(), outside) {
			t.Fatal(tc.image, err)
		}
	}
}
