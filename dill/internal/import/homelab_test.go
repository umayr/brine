package importer_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	importer "github.com/umayr/brine/dill/internal/import"
)

// testdata/homelab holds Compose files of the kind a homelab runs, written for
// this project with made-up names and values. They are not to be edited to fit
// the importer. What the env_file of name.yml asks for is beside it as
// name.<file>, and as name.project.env for .env. Each
// entry says what keeps a file from converting, as "line field"; a file with
// none converts.
var homelab = map[string][]string{
	"dashboard":                 nil,
	"dns-blocker":               nil,
	"dns-server-with-ui":        nil,
	"document-archive":          nil,
	"downloads-behind-vpn":      nil,
	"episode-tracker":           nil,
	"file-cloud":                nil,
	"file-sync":                 {"4 hostname"},
	"git-host":                  nil,
	"home-automation":           nil,
	"login-server":              nil,
	"media-server-host-network": nil,
	"metrics-and-graphs":        nil,
	"password-manager":          nil,
	"photo-app":                 nil,
	"proxy-from-labels":         nil,
	"proxy-with-admin-page":     nil,
	"recipe-box":                nil,
	"uptime-monitor":            nil,
	"video-library":             nil,
}

func TestHomelabFiles(t *testing.T) {
	files, err := filepath.Glob("testdata/homelab/*.yml")
	if err != nil || len(files) != len(homelab) || len(homelab) != 20 {
		t.Fatalf("%d files, %d expectations: %v", len(files), len(homelab), err)
	}
	schema, err := os.ReadFile("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	pkl := os.Getenv("PKL")
	if pkl == "" {
		pkl = "pkl"
	}
	pkl, lookup := exec.LookPath(pkl)
	if lookup != nil && os.Getenv("PKL") != "" {
		t.Fatal(lookup)
	}
	cache := t.TempDir()
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".yml")
		t.Run(name, func(t *testing.T) {
			compose, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			want, known := homelab[name]
			if !known {
				t.Fatal("no expectation")
			}
			for _, side := range []importer.Options{
				{Name: name, Engine: "docker"},
				{Name: name, Engine: "podman"},
				{Name: name, Engine: "docker", PinVolumes: true, ProjectDir: "/srv/" + name},
			} {
				side.EnvFiles = envFiles(t, name)
				result, err := importer.ConvertReport(strings.NewReader(string(compose)), "dill.pkl", side)
				var problems importer.Problems
				if err != nil && !errors.As(err, &problems) {
					t.Fatal(err)
				}
				var got []string
				for _, p := range problems {
					got = append(got, fmt.Sprintf("%d %s", p.Line, p.Field))
				}
				if !slices.Equal(got, want) {
					t.Fatalf("problems %q, want %q: %v", got, want, err)
				}
				if err == nil && lookup == nil {
					evaluate(t, pkl, cache, schema, result)
				}
			}
			if lookup != nil {
				t.Skip("pinned pkl not installed; set PKL")
			}
		})
	}
}

func envFiles(t *testing.T, stack string) map[string]string {
	t.Helper()
	found, err := filepath.Glob("testdata/homelab/" + stack + ".*.env")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, file := range found {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(filepath.Base(file), stack+".")
		if name == "project.env" {
			name = ".env"
		}
		out[name] = string(content)
	}
	return out
}

// evaluate checks a recipe as dill validate does, with a value for each
// variable it needs.
func evaluate(t *testing.T, pkl, cache string, schema []byte, result importer.Result) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"dill.pkl": schema, "compose.pkl": result.Pkl} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	variables := map[string]string{}
	for _, v := range result.Variables {
		if v.Required {
			variables["DILL_VAR_"+v.Name] = "synthetic"
		}
	}
	for name, value := range result.Values {
		variables["DILL_VAR_"+name] = value
		if strings.Contains(string(result.Pkl), value) && strings.Contains(value, "made-up") {
			t.Errorf("the value of %s is in the recipe", name)
		}
	}
	if out, err := exec.Command(pkl, "format", filepath.Join(dir, "compose.pkl")).CombinedOutput(); err != nil {
		t.Errorf("pkl format changes the recipe: %v\n%s\nwritten:\n%s", err, out, result.Pkl)
	}
	got, err := host.Validate(context.Background(), host.ValidateOptions{PklPath: pkl},
		host.Recipe{Root: dir, Entrypoint: "compose.pkl", Variables: variables}, nil)
	if err != nil || !got.Valid {
		t.Fatalf("%v %s %s %+v\n%s", err, got.Reason, got.Detail, got.Diagnostics, result.Pkl)
	}
}
