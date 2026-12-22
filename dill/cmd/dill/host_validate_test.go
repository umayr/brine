//go:build linux || darwin

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// host.Validate and host.Format answer as dill validate and dill fmt do.
func TestHostMatchesValidateAndFmt(t *testing.T) {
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
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	options := host.ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
	variables := map[string]string{"DB_USER": "tester", "DB_PASSWORD": "tester-password"}
	for name, value := range variables {
		t.Setenv(name, value)
	}

	invalid := t.TempDir()
	amends := "amends \"" + filepath.Join(repo, "dill.pkl") + "\"\n"
	for name, body := range map[string]string{
		"syntax.pkl":  amends + "config {{{\n",
		"type.pkl":    amends + "config { name = 1 }\n",
		"runtime.pkl": amends + "config { name = \"x\"; engine = \"docker\"; services { [\"a\"] { image = \"busybox\"; dependsOn { \"missing\" } } } }\n",
		"missing.pkl": amends + "config { name = read(\"env:NOT_SET\"); engine = \"docker\" }\n",
		// Invalid only for the stack name the configuration does not give.
		"names.pkl": amends + "config { engine = \"docker\"; services { [\"a b\"] { image = \"busybox\" } } }\n",
	} {
		if err := os.WriteFile(filepath.Join(invalid, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var files []string
	for _, pattern := range []string{"examples/*/*.pkl", "cmd/dill/testdata/*.pkl", "internal/config/testdata/*.pkl"} {
		found, err := filepath.Glob(filepath.Join(repo, pattern))
		if err != nil || len(found) == 0 {
			t.Fatal("no fixtures", pattern, err)
		}
		files = append(files, found...)
	}
	broken, _ := filepath.Glob(filepath.Join(invalid, "*.pkl"))
	files = append(files, broken...)

	ctx := context.Background()
	valid := 0
	for _, file := range files {
		root := repo
		if filepath.Dir(file) == invalid {
			// The amended schema has to be inside Root.
			root = string(filepath.Separator)
		}
		entrypoint, err := filepath.Rel(root, file)
		if err != nil {
			t.Fatal(err)
		}
		cli := runValidate(ctx, commandOptions{ConfigFile: file, secretFiles: &secretFileState{}}, nil)
		got, err := host.Validate(ctx, options, host.Recipe{Root: root, Entrypoint: entrypoint, Variables: variables}, nil)
		if err != nil {
			t.Fatal(entrypoint, err)
		}
		if got.Valid != (cli == nil) {
			t.Errorf("%s: valid=%v (%s: %s), dill validate: %v", entrypoint, got.Valid, got.Reason, got.Detail, cli)
		}
		if got.Valid {
			valid++
		}

		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		messy := "\n\n" + string(source) + "\n\n"
		for _, text := range []string{string(source), messy} {
			copy := filepath.Join(t.TempDir(), "copy.pkl")
			if err := os.WriteFile(copy, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cli := runFmt(ctx, commandOptions{ConfigFile: copy, Quiet: true}, nil)
			formatted, err := host.Format(ctx, options, text)
			if (err == nil) != (cli == nil) {
				t.Errorf("%s: format: %v, dill fmt: %v", entrypoint, err, cli)
			} else if want, _ := os.ReadFile(copy); err == nil && formatted != string(want) {
				t.Errorf("%s: format differs from dill fmt", entrypoint)
			}
		}
	}
	if valid == 0 || valid == len(files) {
		t.Fatal("fixtures must include valid and invalid files", valid, len(files))
	}
}
