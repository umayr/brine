package web

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The agent's refusal to stop its own stack reaches the reader in its words.
func TestThePageShowsWhyTheAgentKeepsItsStack(t *testing.T) {
	t.Parallel()
	words := "This stack runs the Brine agent; stop or restart it on the host"
	n := (&Handler{}).hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: string(host.ReasonInvalidRequest), Detail: words}})
	if !strings.Contains(n.Text, words) {
		t.Fatalf("%+v", n)
	}
}
