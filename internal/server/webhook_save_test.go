package server

import (
	"testing"

	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/webhooks"
)

// A save of nothing that runs is a skipped step, not a refused one.
func TestASaveOfNothingRunningIsASkippedStep(t *testing.T) {
	t.Parallel()
	skipped := requestStep(runs.Step{}, webhooks.IncomingRequest{Status: webhooks.StatusRejected, Reason: webhooks.ReasonNothingRunning})
	if skipped.State != runs.Skipped {
		t.Fatalf("%+v", skipped)
	}
}
