package server

import (
	"testing"

	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// A schedule without a job saves the stack's data, not a job, and is refused
// before anything is sent when it cannot run.
func TestHostTriggerSavesData(t *testing.T) {
	t.Parallel()
	_, d, host, tr := hostAutomationRig(t)
	tr.Action = webhooks.ActionBackup
	testutil.OK(t, d.Validate(t.Context(), tr))
	if got := run(d, tr, "never"); got.Status != "rejected" || got.Reason != "never_deployed" || host.applies != 0 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	deploy := tr
	deploy.Action = "deploy"
	if got := run(d, deploy, "deploy"); got.Outcome != "success" {
		t.Fatalf("%+v", got)
	}
	// The host lists no upload, so the deploy's files are gone.
	if got := run(d, tr, "gone"); got.Status != "rejected" || got.Reason != "deployed_files_gone" || host.applies != 1 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}
	host.readOnly = true
	if got := run(d, tr, "read-only"); got.Status != "rejected" || host.applies != 1 {
		t.Fatalf("%+v applies=%d", got, host.applies)
	}

	skipped := requestStep(runs.Step{}, webhooks.IncomingRequest{Status: webhooks.StatusRejected, Reason: webhooks.ReasonNothingRunning})
	if skipped.State != runs.Skipped {
		t.Fatalf("%+v", skipped)
	}
}
