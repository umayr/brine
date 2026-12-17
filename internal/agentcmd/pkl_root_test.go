package agentcmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/loader"
)

func TestPklRootIsTheStagedSnapshot(t *testing.T) {
	stage := "/srv/staging/snapshot-" + strings.Repeat("a", 32)
	for entrypoint, root := range map[string]string{
		stage + "/compose.pkl":     stage,
		stage + "/app/compose.pkl": stage,
		"/elsewhere/compose.pkl":   "/elsewhere",
	} {
		if env := pklEnv("/pkl", entrypoint); !slices.Contains(env, "DILL_PKL_ROOT_DIR="+root) {
			t.Fatal(entrypoint, env)
		}
	}
}

// What a staged project may and may not read, evaluated as an agent child does.
func TestStagedProjectCannotLeaveItsSnapshot(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(base, "snapshot-"+strings.Repeat("b", 32))
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const outside = "SENTINEL-outside-the-snapshot"
	write(filepath.Join(base, "private.txt"), outside)
	write(filepath.Join(base, "private.pkl"), `value = "`+outside+`"`)
	write(filepath.Join(stage, "lib", "flags.pkl"), `value = "inside"`)
	write(filepath.Join(stage, "lib", "image.txt"), "busybox")
	entry := filepath.Join(stage, "app", "compose.pkl")
	evaluate := func(imports, image string) (*config.DillConfig, error) {
		write(entry, imports+"\noutput { renderer = new JsonRenderer {} }\nconfig = new Dynamic {\n  name = \"app\"\n  engine = \"docker\"\n  services = new Mapping { [\"web\"] = new Dynamic { image = "+image+" } }\n}\n")
		for _, pair := range pklEnv("", entry) {
			if key, value, _ := strings.Cut(pair, "="); key == loader.RootDirEnv {
				t.Setenv(key, value)
			}
		}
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
		t.Fatal("staged project started a process", err)
	}
}
