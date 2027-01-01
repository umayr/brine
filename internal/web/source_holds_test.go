package web

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/webhooks"
)

// Whatever holds a stack's source from automation is said wherever something did
// not run because of it. A new hold is found in the file that makes them.
func TestEveryHoldReasonIsSaid(t *testing.T) {
	made, err := os.ReadFile("../hostdeploy/agent_source.go")
	if err != nil {
		t.Fatal(err)
	}
	holds := hostdeploy.SourceHolds()
	named := regexp.MustCompile(`Named\("([a-z_]+)"`).FindAllStringSubmatch(string(made), -1)
	for _, one := range named {
		if !slices.Contains(holds, one[1]) {
			t.Error(one[1], "is not in hostdeploy.SourceHolds")
		}
	}
	if len(named) != len(holds) || len(holds) == 0 {
		t.Fatal("holds made and listed:", len(named), len(holds))
	}
	for _, code := range holds {
		// The alert of a refused stop.
		if !webhooks.ToldAsHeld(webhooks.Event{Type: webhooks.OperationRejected, Action: "stop", Reason: code}) {
			t.Error(code, "sends no alert for a refused stop")
		}
		// Activity.
		request := webhooks.IncomingRequest{ID: "r", Binding: webhooks.Trigger{Action: "stop"}, Status: "rejected", Reason: code}
		records := webhookRecords([]webhooks.IncomingRequest{request}, activityNames{})
		if len(records) != 1 || !strings.HasPrefix(records[0].Note, "Refused, because ") || !strings.Contains(records[0].Note, "keeps running") {
			t.Errorf("%s in Activity: %+v", code, records)
		}
		// The list of requests under Settings, Webhooks.
		if heldNotes[code] == "" {
			t.Error(code, "shows as a code in the list of requests")
		}
		// What a rule left, and a scheduled run that did not happen.
		if ruleReason(code) == "Reason: "+code+"." || ruleReasons[code] == "" {
			t.Error(code, "has no words for an update rule")
		}
		if findings.BackupReasons[code] == "" {
			t.Error(code, "has no words for a scheduled run")
		}
		// A service's stop.
		if heldStopHint(code, hostdeploy.ActionStop) == "" {
			t.Error(code, "gives no hint about Stop")
		}
	}
}
