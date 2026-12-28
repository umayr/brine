package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
)

// The review says where a volume Dill did not make came from.
func TestReviewSaysWhereAVolumeCameFrom(t *testing.T) {
	t.Parallel()
	r, _ := updateRig(t, "paired", hosttest.NewImage())
	r.host.Answer = nil
	r.host.Volumes = []*agentapi.Volume{{Name: "web_pg", ComposeProject: "web"}, {Name: "web_logs"}}
	review := r.post("/web/stacks/local/web/host/plan", url.Values{}).Body.String()
	for _, want := range []string{"data-host-volumes-other", "from Compose project", "not made by Dill", `name="take_over"`, "Use the existing data in these volumes"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
	if strings.Contains(review, "from an earlier stack") {
		t.Fatalf("review calls it an earlier stack's: %s", review)
	}
}
