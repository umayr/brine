package web

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// An agent older than this Brine that cannot read the recipe is said to need
// upgrading, with both versions. Any other agent's refusal says nothing more.
func TestOlderAgentThatCannotReadTheRecipeIsSaidToNeedUpgrading(t *testing.T) {
	const hint = "This host's agent runs Brine v0.19.0, older than this Brine (v0.20.0), and may not know everything in the stack file: upgrade the agent"
	for agent, want := range map[string]string{"v0.19.0": hint, "v0.20.0": "", "v0.21.0": "", "dev": "", "": ""} {
		r := rollbackRig(t, "paired")
		r.svc.BrineVersion = "v0.20.0"
		r.host.agentVersion, r.host.unevaluable = agent, true
		_, err := r.handler.AutomateHostDeploy(context.Background(), "web", "api: k", hostdeploy.ActionUp, "", true, nil)
		var refused *hostdeploy.Refused
		if !errors.As(err, &refused) || refused.Upgrade != want {
			t.Fatalf("%q: %v", agent, err)
		}
		page := strings.ReplaceAll(r.plan(nil), "&#39;", "'")
		if got := strings.Contains(page, hint); got != (want != "") {
			t.Fatalf("%q: page has the hint: %v\n%s", agent, got, page)
		}
	}
}
