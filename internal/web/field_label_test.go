package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestMountChangesAreNamedByTheirPath(t *testing.T) {
	t.Parallel()
	change := &agentapi.PlannedChange{Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: "web"},
		Fields: []*agentapi.PlannedField{{Name: "volume./etc/greeting.txt"}, {Name: "image"}}}
	if got := driftChange(change); !strings.Contains(got, "(mount at /etc/greeting.txt, image)") {
		t.Fatalf("drift: %q", got)
	}
}
