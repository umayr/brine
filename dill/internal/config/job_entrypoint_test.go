package config

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestJobEntrypointActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(job string) (*DillConfig, error) {
		source := fmt.Sprintf("amends \"file://%s\"\nconfig {\n  jobs { [\"j\"] { image = \"alpine\"; command = List(\"echo hi\")\n%s\n } }\n  services { [\"web\"] { image = \"nginx\" } }\n}\n", schema, job)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	cfg, err := load(`entrypoint = List("sh", "-c")`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Jobs["j"].Entrypoint; !slices.Equal(got, []string{"sh", "-c"}) {
		t.Fatalf("decoded: %q", got)
	}
	for _, bad := range []string{`entrypoint = List()`, `entrypoint = List("")`, `entrypoint = "sh"`} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestJobEntrypoint(t *testing.T) {
	t.Parallel()
	job := &Job{Image: "alpine", Command: []string{"true"}}
	cfg := &DillConfig{Jobs: map[string]*Job{"j": job}}
	// Unset, it stays out of the serialized job, so down-hook digests are unchanged.
	if b, _ := jsonMarshal(job); strings.Contains(string(b), "entrypoint") {
		t.Fatalf("unset entrypoint serialized: %s", b)
	}
	for name, entrypoint := range map[string][]string{"empty": {}, "no executable": {""}, "NUL": {"sh", "a\x00"}} {
		job.Entrypoint = entrypoint
		if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), `job "j"`) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
