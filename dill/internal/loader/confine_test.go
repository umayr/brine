package loader_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/loader"
)

// What a project confined to its directory may and may not read.
func TestConfinedProjectCannotLeaveItsRoot(t *testing.T) {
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
	t.Setenv(loader.RootDirEnv, stage)
	evaluate := func(imports, image string) (*config.DillConfig, error) {
		write(entry, imports+"\noutput { renderer = new JsonRenderer {} }\nconfig = new Dynamic {\n  name = \"app\"\n  engine = \"docker\"\n  services = new Mapping { [\"web\"] = new Dynamic { image = "+image+" } }\n}\n")
		return config.Load(context.Background(), entry)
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

	// A project's own settings can neither widen the limit nor start a reader.
	marker := filepath.Join(base, "reader-ran")
	write(filepath.Join(base, "reader.sh"), "#!/bin/sh\ntouch '"+marker+"'\n")
	write(filepath.Join(stage, "app", "PklProject"), `amends "pkl:Project"
evaluatorSettings {
  rootDir = "/"
  allowedResources { "file:"; "prop:"; "env:"; "ext:" }
  externalResourceReaders { ["ext"] { executable = "`+filepath.Join(base, "reader.sh")+`" } }
}
`)
	t.Chdir(filepath.Dir(entry))
	for _, image := range []string{`read("ext:x").text`, `read("file:` + base + `/private.txt").text`} {
		if _, err := evaluate("", image); err == nil || strings.Contains(err.Error(), outside) {
			t.Fatal(image, err)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("confined project started a process", err)
	}
}

// Projects carry PklProject files, so dependency imports must keep working
// under the confinement. Remote packages need a network; a local one does not.
func TestConfinedProjectDependencies(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(base, "project")
	app := filepath.Join(stage, "app")
	for path, body := range map[string]string{
		"lib/PklProject": `amends "pkl:Project"
package { name = "lib"; version = "1.0.0"; baseUri = "package://example.com/lib"; packageZipUrl = "https://example.com/lib.zip" }
`,
		"lib/flags.pkl":  `image = "busybox"`,
		"app/PklProject": "amends \"pkl:Project\"\ndependencies { [\"lib\"] = import(\"../lib/PklProject\") }\n",
		"app/compose.pkl": `import "@lib/flags.pkl"
output { renderer = new JsonRenderer {} }
config = new Dynamic {
  name = "app"
  engine = "docker"
  services = new Mapping { ["web"] = new Dynamic { image = flags.image } }
}
`,
	} {
		path = filepath.Join(stage, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resolve := exec.Command(pkl, "project", "resolve")
	resolve.Dir = app
	if out, err := resolve.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	t.Setenv(loader.RootDirEnv, stage)
	t.Chdir(app)
	cfg, err := config.Load(context.Background(), filepath.Join(app, "compose.pkl"))
	if err != nil || cfg.Services["web"].Image != "busybox" {
		t.Fatal(err)
	}
}
