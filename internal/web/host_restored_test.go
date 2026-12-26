package web

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// After a restore that worked, the note says whose the data is and what the
// next deploy runs, and says so too when the service did not come up.
func TestRestoredNote(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcome, state, want string
	}{
		"healthy":        {"succeeded", "done", "To stay on the older image"},
		"unhealthy":      {"failed", "done", "web may be down or unhealthy"},
		"unknown":        {"unknown", "done", "Whether web is running is unknown"},
		"failed restore": {"failed", "failed", ""},
	} {
		result, err := protojson.Marshal(&agentapi.DeployResult{Outcome: c.outcome, Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "s", Service: "web"}, Verb: "restore", State: c.state}}})
		if err != nil {
			t.Fatal(err)
		}
		got := RestoredNote(&hostdeploy.Record{Outcome: hostdeploy.Outcome(c.outcome), Result: result})
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
		if c.outcome == "succeeded" && strings.Contains(got, "unhealthy") {
			t.Errorf("%s: %q", name, got)
		}
	}
}
