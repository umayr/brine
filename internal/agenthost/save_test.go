package agenthost

import (
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// A save is converted as itself, and never changes which uploaded files are
// the stack's current ones.
func TestSaveAction(t *testing.T) {
	t.Parallel()
	if actions[agentapi.DeployAction_DEPLOY_ACTION_SAVE] != host.Save {
		t.Fatal(actions[agentapi.DeployAction_DEPLOY_ACTION_SAVE])
	}
	done := host.Result{Action: host.Save, Outcome: host.OutcomeSucceeded}
	if changedSomething(done) {
		t.Fatal("a save changed the stack")
	}
}
