package host_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Every kind of bind a file can be used through, and those that are not ours.
const bound = `amends "dill:schema"
name = "monitoring"
services {
  ["prometheus"] {
    image = "busybox"
    mounts {
      ["/etc/prometheus/prometheus.yml"] { bind = "./prometheus.yml"; readOnly = true }
      ["/etc/prometheus/rules"] { bind = "./rules" }
      ["/missing"] { bind = "./nothing.yml" }
      ["/host"] { bind = "/etc/localtime"; readOnly = true }
      ["/link"] { bind = "./link.yml" }
      ["/outside"] { bind = "../elsewhere" }
    }
    snapshot { image = "busybox"; save { "true" }; keep { count = 1 }; mounts { ["/s"] { bind = "./save.sh" } } }
  }
  ["grafana"] {
    image = "busybox"
    mounts { ["/etc/rules"] { bind = "./rules" } }
  }
}
jobs {
  ["cleanup"] {
    image = "busybox"
    command { "true" }
    mounts { ["/c"] { bind = "./prometheus.yml" } }
  }
}
`

func TestValidateBinds(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{".", "apps/monitoring"} {
		root := project(t, map[string]string{
			filepath.Join(folder, "compose.pkl"):    bound,
			filepath.Join(folder, "prometheus.yml"): "global:\n",
			filepath.Join(folder, "rules/disk.yml"): "groups: []\n",
		})
		if err := os.Symlink("prometheus.yml", filepath.Join(root, folder, "link.yml")); err != nil {
			t.Fatal(err)
		}
		// The temporary folders of macOS are behind a link themselves; a second
		// one makes it so elsewhere.
		linked := filepath.Join(t.TempDir(), "linked")
		if err := os.Symlink(root, linked); err != nil {
			t.Fatal(err)
		}
		got := validate(t, linked, filepath.Join(folder, "compose.pkl"), nil, nil)
		if !got.Valid {
			t.Fatal(got)
		}
		want := []host.ProjectBind{
			{Path: "link.yml", Services: []string{"prometheus"}},
			{Path: "nothing.yml", Services: []string{"prometheus"}},
			{Path: "prometheus.yml", Services: []string{"prometheus"}, Jobs: []string{"cleanup"}},
			{Path: "rules", Services: []string{"grafana", "prometheus"}},
			{Path: "save.sh", Services: []string{"prometheus"}},
		}
		if !reflect.DeepEqual(got.Binds, want) {
			t.Fatalf("%s: %+v", folder, got.Binds)
		}
	}
}

func TestBindCovers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		bind, file string
		covers     bool
	}{
		{"rules", "rules/disk.yml", true},
		{"rules", "rules", true},
		{"rules", "rules.yml", false},
		{"rules/disk.yml", "rules", false},
		{".", "compose.pkl", true},
	} {
		if got := (host.ProjectBind{Path: c.bind}).Covers(c.file); got != c.covers {
			t.Errorf("%s covers %s: %v", c.bind, c.file, got)
		}
	}
}

func TestValidateBindsWithBindRoot(t *testing.T) {
	t.Parallel()
	root := project(t, map[string]string{"apps/compose.pkl": bound})
	got, err := host.Validate(t.Context(), pklOptions(t), host.Recipe{Root: root, Entrypoint: "apps/compose.pkl", BindRoot: t.TempDir()}, nil)
	if err != nil || !got.Valid || len(got.Binds) != 5 || got.Binds[2].Path != "prometheus.yml" {
		t.Fatal(got, err)
	}
}
