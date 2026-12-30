//go:build linux || darwin

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
)

// What an earlier release noted of a job without a schedule is what is noted of
// it now: its keyed hash does not change, so no plan calls it changed.
func TestAJobWithoutAScheduleIsNotedAsBefore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "identity.key"), bytes.Repeat([]byte("k"), 32), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	h := &Host{state: state}
	timeout := config.GracePeriod(90)
	cfg := &config.DillConfig{Jobs: map[string]*config.Job{"backup": {
		Image: "busybox", Command: []string{"true"}, Environment: map[string]string{"A": "x"},
		Trigger: "manual", Timeout: &timeout, OnDeploy: "wait",
	}}}

	// Written down from a release without schedules.
	const noted = `{"backup":{"manual":true,"onDeploy":"wait","timeout":90000000000,` +
		`"recipe":"372028a9faff5a8267aa160d0bb6f430d7b5e2774b959aff7691e681f40eb941"}}`
	if got := string(marshal(h.jobsOf(cfg))); got != noted {
		t.Fatal(got)
	}
	var before deployedJobs
	if err := json.Unmarshal([]byte(`{"jobs":`+noted+`}`), &before); err != nil {
		t.Fatal(err)
	}
	if planned := h.planJobs(cfg, &before); len(planned) != 0 {
		t.Fatal(planned)
	}
}
