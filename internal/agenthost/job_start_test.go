package agenthost

import (
	"testing"

	"github.com/umayr/brine/dill/host"
)

// The agent has no message that asks for a job to be started yet.
func TestNoAgentActionStartsAJob(t *testing.T) {
	t.Parallel()
	for in, action := range actions {
		if action == host.JobStart {
			t.Fatal(in)
		}
	}
}
