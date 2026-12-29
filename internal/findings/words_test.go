package findings

import (
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// A rolled back request says what the host said of the failure.
func TestRestoredReason(t *testing.T) {
	t.Parallel()
	back := &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, State: "restored",
		Detail: "the previous container is back: port 8092 is already in use; rolled back: web restored"}
	raw, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Resources: []*agentapi.ResourceResult{back}})
	if err != nil {
		t.Fatal(err)
	}
	if got := restoredReason(&hostdeploy.Record{Result: raw}); got != "Port 8092 is already in use." {
		t.Errorf("reason %q", got)
	}
}

func TestOutcomeReasonNamesAJobOnce(t *testing.T) {
	for kind, c := range map[string][2]string{
		"job":     {"job seed exited with 3", "Job seed exited with 3."},
		"service": {"it did not start", "Service seed: it did not start."},
	} {
		raw, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: kind, Name: "seed"}, State: "failed", Detail: c[0]}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := OutcomeReason(&hostdeploy.Record{Outcome: hostdeploy.OutcomeFailed, Result: raw}); got != c[1] {
			t.Errorf("%s: %q, want %q", kind, got, c[1])
		}
	}
}

// A job that did not start says which service held it back, and why.
func TestOutcomeReasonOfAJobThatDidNotStart(t *testing.T) {
	code := int32(0)
	for want, step := range map[string]*agentapi.DeployStep{
		"The health check of db failed. The job was not started.": {Kind: "health", Cause: "unhealthy"},
		"Db was not healthy in time. The job was not started.":    {Kind: "health", Cause: "timeout"},
		"Db is stopped. The job was not started.":                 {Kind: "waiting", Cause: "exited", ExitCode: &code},
	} {
		step.State, step.Resource = "failed", &agentapi.DeployResource{Kind: "container", Name: "app_db", Service: "db"}
		raw, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Steps: []*agentapi.DeployStep{step}, Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "job", Name: "report"}, State: "not_attempted"}}})
		if err != nil {
			t.Fatal(err)
		}
		rec := &hostdeploy.Record{State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeFailed, Action: hostdeploy.ActionJob, Result: raw}
		if got := OutcomeReason(rec); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
