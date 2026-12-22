package dill

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/umayr/dill/host"
)

func TestServiceImages(t *testing.T) {
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("pkl is not installed")
	}
	if pkl, err = filepath.Abs(pkl); err != nil {
		t.Fatal(err)
	}
	list, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/umayr/dill").Output()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(string(list[:len(list)-1]), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	main := "amends \"dill.pkl\"\nconfig {\n  services {\n    [\"web\"] { image = \"nginx:1\"; platform = \"linux/arm64\" }\n    [\"db\"] { image = \"postgres:17\"; pullPolicy = \"never\" }\n  }\n}\n"
	for name, text := range map[string]string{"dill.pkl": string(schema), "main.pkl": main} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := New()
	r.InProcess = &host.ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
	r.ResolveStack = func(string) (string, error) { return "demo", nil }
	got, err := r.ServiceImages(context.Background(), filepath.Join(dir, "main.pkl"))
	if err != nil || got["web"].Platform != "linux/arm64" || got["db"].PullPolicy != "never" || got["web"].PullPolicy != "missing" {
		t.Fatalf("%v %v", got, err)
	}
}
