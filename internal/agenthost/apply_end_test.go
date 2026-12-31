package agenthost

import (
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Why a deploy failed in its checks is in no resource: the answer says it.
func TestApplyEndSaysWhyTheChecksFailed(t *testing.T) {
	t.Parallel()
	why := &host.Error{Reason: host.ReasonEngineError, Detail: "the engine rejected ulimits"}
	resource := func(state host.ResourceState) []host.ResourceResult {
		return []host.ResourceResult{{Resource: host.Resource{Kind: host.Container, Name: "app-web"}, State: state}}
	}
	for name, c := range map[string]struct {
		result host.Result
		want   string
	}{
		"declined":              {host.Result{Outcome: host.OutcomeDeclined}, why.Detail},
		"failed in its checks":  {host.Result{Outcome: host.OutcomeFailed, Resources: resource(host.ResourceNotAttempted)}, why.Detail},
		"failed at a container": {host.Result{Outcome: host.OutcomeFailed, Resources: resource(host.ResourceFailed)}, ""},
	} {
		c.result.RequestID = "r"
		end, err := applyEnd(t.Context(), c.result, why)
		if got := end.GetResult().GetDetail(); err != nil || got != c.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
