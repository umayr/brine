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
// the importer. An .env file beside one is what its env_file asks for. Each
// entry says what keeps a file from converting, as "line field"; a file with
// none converts.
var homelab = map[string][]string{
	"dashboard":                 nil,
	"dns-blocker":               nil,
	"dns-server-with-ui":        nil,
	"document-archive":          {"6 env_file"},
	"downloads-behind-vpn":      nil,
	"episode-tracker":           nil,
	"file-cloud":                nil,
	"file-sync":                 {"4 hostname"},
	"git-host":                  nil,
	"home-automation":           nil,
	"login-server":              {"5 env_file", "20 env_file", "35 env_file"},
	"media-server-host-network": nil,
	"metrics-and-graphs":        nil,
	"password-manager":          nil,
	"photo-app":                 {"8 env_file", "19 env_file"},
	"proxy-from-labels":         nil,
	"proxy-with-admin-page":     nil,
	"recipe-box":                {"5 deploy"},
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
			variables[v.Name] = "synthetic"
		}
	}
	got, err := host.Validate(context.Background(), host.ValidateOptions{PklPath: pkl, PklCacheDir: cache},
		host.Recipe{Root: dir, Entrypoint: "compose.pkl", Variables: variables}, nil)
	if err != nil || !got.Valid {
		t.Fatalf("%v %s %s %+v\n%s", err, got.Reason, got.Detail, got.Diagnostics, result.Pkl)
	}
}
