package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// An agent of another version is refused with both versions wherever a person
// looks after an upgrade of Brine, and is one thing to do, however many stacks
// it has. The command to upgrade it is on the host's page.
func TestAnAgentOfAnotherVersionIsSaidEverywhere(t *testing.T) {
	t.Parallel()
	for _, agentVersion := range []string{"v0.41.0", "v0.43.0"} {
		rig := newGroupsRig(t)
		rig.lab.Manager().SetBrineVersion("v0.42.0")
		st := testutil.Stacks(t, "")
		useStacks(t, rig.handler, st)
		enableDeploys(t, rig.handler, hosttest.Requests(rig.lab.Manager(), hostdeploy.NewStore(t.TempDir())), false)
		id, _ := rig.pair("edge", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("e"), func(s *hosttest.Service) { s.Description.AgentVersion = agentVersion })
		for _, name := range []string{"one", "two", "three"} {
			addStack(t, st, name, id)
		}
		note := "Agent " + agentVersion + ", Brine v0.42.0"
		hasAll(t, "Hosts", rig.get("/hosts").Body.String(), ">refused<", "Brine "+agentVersion+" and this Brine is v0.42.0")
		page := rig.get("/hosts/" + id).Body.String()
		hasAll(t, "the host", page, note[:len("Agent ")-1], agentVersion, "v0.42.0", "data-host-upgrade", "It stays paired and its apps keep running")
		hasNone(t, "the host", page, "BRINE_JOIN")
		hasAll(t, "a stack", rig.get("/stacks/two").Body.String(), "was refused", "Its agent runs Brine "+agentVersion+" and this Brine is v0.42.0")
		if attention := rig.get("/attention").Body.String(); strings.Count(attention, "data-attention=") != 1 || !strings.Contains(attention, agentVersion) {
			t.Errorf("Attention: %s", attention)
		}
	}
}
