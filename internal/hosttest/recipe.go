package hosttest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/dill"
)

// Recipe stands in for the pkl program of a runner: every recipe evaluates to
// the one last set, and none can be read before that.
type Recipe struct{ bin string }

// FakeRecipe has runner evaluate through a new Recipe.
func FakeRecipe(t testing.TB, runner *dill.Runner) Recipe {
	t.Helper()
	r := Recipe{filepath.Join(t.TempDir(), "pkl")}
	script := `#!/bin/sh
[ "$1" = eval ] && echo "$*" >>"$0.evaluations"
[ -f "$0.jobs" ] && exec cat "$0.jobs"
echo "Cannot evaluate this synthetic stack" >&2
exit 1
`
	if err := os.WriteFile(r.bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.InProcess = &host.ValidateOptions{PklPath: r.bin}
	return r
}

// Jobs makes the recipe one with these jobs.
func (r Recipe) Jobs(t testing.TB, names ...string) {
	t.Helper()
	r.set(t, map[string]any{"image": "busybox"}, names)
}

// Snapshot makes the recipe one whose service has a snapshot block, which saves
// while the service runs if live, and that has these jobs.
func (r Recipe) Snapshot(t testing.TB, live bool, jobs ...string) {
	t.Helper()
	block := map[string]any{"image": "busybox", "save": []string{"true"}, "restore": []string{"true"}, "keep": map[string]any{"count": 1}}
	if live {
		block["saveWhile"] = "running"
	}
	r.set(t, map[string]any{"image": "busybox", "snapshot": block}, jobs)
}

func (r Recipe) set(t testing.TB, service map[string]any, names []string) {
	t.Helper()
	jobs := map[string]any{}
	for _, name := range names {
		jobs[name] = map[string]any{"image": "busybox", "command": []string{"true"}}
	}
	answer, err := json.Marshal(map[string]any{"config": map[string]any{"engine": "docker", "services": map[string]any{"web": service}, "jobs": jobs}})
	if err == nil {
		err = os.WriteFile(r.bin+".jobs", answer, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Unreadable makes the recipe one that does not evaluate.
func (r Recipe) Unreadable(t testing.TB) {
	t.Helper()
	if err := os.Remove(r.bin + ".jobs"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

// Evaluations counts how often a recipe was evaluated.
func (r Recipe) Evaluations(t testing.TB) int {
	t.Helper()
	data, err := os.ReadFile(r.bin + ".evaluations")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return bytes.Count(data, []byte("\n"))
}
