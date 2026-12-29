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
