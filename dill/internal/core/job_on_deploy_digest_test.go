package core_test

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// onDeploy is no part of what a job is.
func TestOnDeployChangesNoRevisionOrDownHookDigest(t *testing.T) {
	cfg := storageConfig()
	revision, spec := jobRevision(t, cfg)
	changed := storageConfig()
	changed.Jobs["migrate"].OnDeploy = "wait"
	again, other := jobRevision(t, changed)
	if again != revision {
		t.Fatal("the revision follows onDeploy")
	}
	for label, value := range spec.Labels {
		if other.Labels[label] != value && label != orchestrator.JobStartedLabel {
			t.Fatal("a label follows onDeploy: ", label)
		}
	}
	digest := func(onDeploy string) string {
		t.Helper()
		cfg := digestFixture()
		cfg.Jobs["migrate"].OnDeploy = onDeploy
		sum, err := config.DownHookDigest(cfg, "web")
		if err != nil || sum == "" {
			t.Fatal(sum, err)
		}
		if cfg.Jobs["migrate"].OnDeploy != onDeploy {
			t.Fatal("the recipe was changed")
		}
		return sum
	}
	if digest("") != digest("wait") {
		t.Fatal("the down-hook digest follows onDeploy")
	}
}
