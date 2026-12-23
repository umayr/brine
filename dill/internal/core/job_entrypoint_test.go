package core_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
)

// A job's entrypoint is run, and a change of it makes a manual success stale.
func TestJobEntrypointIsPartOfTheRun(t *testing.T) {
	cfg := jobConfig(config.Job{Trigger: "manual", Entrypoint: []string{"sh", "-c"}, Command: []string{"migrate"}})
	f := &storageFake{jobFake: newJobFake()}
	if err := core.RunJob(context.Background(), f, "stack", cfg, "init", false); err != nil {
		t.Fatal(err)
	}
	if len(f.specs) != 1 || !slices.Equal(f.specs[0].Entrypoint, []string{"sh", "-c"}) {
		t.Fatalf("specs %+v", f.specs)
	}
	if err := runHook(f.jobFake, cfg); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	cfg.Jobs["init"].Entrypoint = []string{"bash", "-c"}
	if err := runHook(f.jobFake, cfg); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("changed entrypoint: %v", err)
	}
}
