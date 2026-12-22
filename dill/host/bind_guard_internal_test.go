package host

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A plan is refused when a bind source would move away from data to a path
// that is missing or empty, and allowed otherwise.
func TestStrandedBinds(t *testing.T) {
	dir := t.TempDir()
	full := filepath.Join(dir, "full")
	empty := filepath.Join(dir, "empty")
	file := filepath.Join(dir, "file")
	for _, path := range []string{full, empty} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(full, "written"), file} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(dir, "missing")
	copied := filepath.Join(dir, "copied")
	if err := os.Mkdir(copied, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "written"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "elsewhere"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	// inside says the new source is in BindRoot, where the move is Dill's own and
	// the old path must be kept entirely; elsewhere it is the operator's choice.
	for name, test := range map[string]struct {
		had, want       string
		refused, inside bool
	}{
		"data to empty":          {full, empty, true, false},
		"data to missing":        {full, missing, true, false},
		"file to missing":        {file, missing, true, false},
		"data to data":           {full, file, false, false},
		"data to other data":     {full, other, false, false},
		"inside, data to a copy": {full, copied, false, true},
		"inside, data to other":  {full, other, true, true},
		"inside, data to a file": {full, file, true, true},
		"inside, data to empty":  {full, empty, true, true},
		"empty to empty":         {empty, missing, false, false},
		"missing to empty":       {missing, empty, false, false},
		"same source":            {full, full, false, false},
		"secret value kept":      {full, filepath.Join(dir, "planted-value"), true, false},
	} {
		bindRoot := filepath.Join(dir, "elsewhere")
		if test.inside {
			bindRoot = dir
		}
		mount, _ := json.Marshal(map[string]any{"type": "bind", "source": test.want, "target": "/data"})
		cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Mounts: []json.RawMessage{mount}}}}
		live := []liveState{{Name: "app_web", Live: &orchestrator.LiveConfig{Volumes: []config.VolumeMount{
			{Type: "bind", Source: test.had, Target: "/data"},
			{Type: "bind", Source: full, Target: "/elsewhere"},
		}}}}
		err := strandedBinds(cfg, "app", live, []string{"planted-value"}, (&evaluated{bindRoot: bindRoot}).reproduces)
		var failure *Error
		if refused := errors.As(err, &failure); refused != test.refused {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !test.refused {
			continue
		}
		if failure.Reason != ReasonDataLeftBehind || !strings.Contains(failure.Detail, test.had) || !strings.Contains(failure.Detail, "move the data first, or move "+test.had+" aside to leave it behind") {
			t.Errorf("%s: %s: %s", name, failure.Reason, failure.Detail)
		}
		if strings.Contains(failure.Detail, "planted-value") {
			t.Errorf("%s: a known value is in %q", name, failure.Detail)
		}
	}
}

// Relative bind sources resolve as the dill command resolves them, against the
// entrypoint's directory, unless BindRoot is set: then against BindRoot joined
// with that directory's place inside Root. ../ is resolved, not refused.
func TestBindRootResolution(t *testing.T) {
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		if pkl, _ = exec.LookPath("pkl"); pkl == "" {
			t.Skip("Pkl unavailable")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	recipe := `amends "../dill.pkl"
config { services { ["web"] { image = "busybox"
  mounts { new BindMount { source = "./data"; target = "/data" } new BindMount { source = "../shared"; target = "/shared" } new BindMount { source = "/srv/abs"; target = "/abs" } } } } }
`
	for name, body := range map[string]string{"dill.pkl": string(schema), "app/main.pkl": recipe} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bindRoot := t.TempDir()
	options := ValidateOptions{PklPath: pkl, PklCacheDir: t.TempDir()}
	for _, test := range []struct {
		bindRoot string
		want     map[string]string
	}{
		{"", map[string]string{"/data": filepath.Join(root, "app", "data"), "/shared": filepath.Join(root, "shared"), "/abs": "/srv/abs"}},
		{bindRoot, map[string]string{"/data": filepath.Join(bindRoot, "app", "data"), "/shared": filepath.Join(bindRoot, "shared"), "/abs": "/srv/abs"}},
	} {
		confined, path, err := prepare(options, Recipe{Root: root, Entrypoint: "app/main.pkl", BindRoot: test.bindRoot})
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(config.WithConfinedEvaluation(t.Context(), confined), path)
		if err != nil {
			t.Fatal(err)
		}
		mounts, err := cfg.Services["web"].NormalizedVolumes()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, m := range mounts {
			got[m.Target] = m.Source
		}
		for target, source := range test.want {
			if got[target] != source {
				t.Errorf("BindRoot %q: %s from %q, want %q", test.bindRoot, target, got[target], source)
			}
		}
	}
}
