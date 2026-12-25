package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// An agent that cannot report disk usage says so: no numbers, nothing to remove.
func TestDiskUsageOfAnOlderAgent(t *testing.T) {
	rig := newGroupsRig(t)
	id, _ := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, hosttest.NewEngine("ea"))
	enableDeploys(t, rig.handler, hostdeploy.New(rig.lab.Manager(), hostdeploy.NewStore(t.TempDir()), nil), false)
	if w := rig.get("/web/disk?host=nope"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}
	body := rig.get("/web/disk?host=" + id).Body.String()
	if !strings.Contains(body, "Update the agent") || strings.Contains(body, "/web/disk/remove") || strings.Contains(body, "disk-table") {
		t.Error(body)
	}
}
