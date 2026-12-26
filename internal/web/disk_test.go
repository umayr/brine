package web

import (
	"net/http"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

func TestDiskUsageOfAnUnknownHost(t *testing.T) {
	t.Parallel()
	rig := newGroupsRig(t)
	enableDeploys(t, rig.handler, hosttest.Requests(rig.lab.Manager(), hostdeploy.NewStore(t.TempDir())), false)
	if w := rig.get("/web/disk?host=nope"); w.Code != http.StatusNotFound {
		t.Errorf("unknown host: %d", w.Code)
	}
}
