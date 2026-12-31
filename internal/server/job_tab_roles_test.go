//go:build linux || darwin

package server

import (
	"net/http"
	"testing"

	"github.com/umayr/brine/internal/auth"
)

// The routes of a stack's Jobs tab: who reaches each, and that no token limited
// to stacks does, of its own stack or another.
func TestTheJobsTabRefuses(t *testing.T) {
	t.Parallel()
	rig := newLimitedRig(t)
	viewer := rig.session(t, "sso:viewer", auth.RoleViewer)
	deployer := rig.session(t, "sso:deployer", auth.RoleDeployer)
	token := rig.limited("app", auth.RightDeploy, "app")
	for _, route := range []struct {
		method, path string
		need         auth.Role
	}{
		{http.MethodGet, "/job-tab", auth.RoleViewer},
		{http.MethodGet, "/job-tab/sync/runs/r1/log", auth.RoleViewer},
		{http.MethodPost, "/job-tab/sync/run", auth.RoleDeployer},
		{http.MethodPost, "/job-tab/sync/stop", auth.RoleDeployer},
		{http.MethodPost, "/job-tab/sync/pause", auth.RoleDeployer},
		{http.MethodPost, "/job-tab/sync/resume", auth.RoleDeployer},
		{http.MethodPost, "/save-tab/db/pause", auth.RoleDeployer},
		{http.MethodPost, "/save-tab/db/resume", auth.RoleDeployer},
	} {
		for _, stack := range []string{"app", "other"} {
			path := "/web/stacks/local/" + stack + route.path
			if rig.admits(withToken(token, route.method, path)) {
				t.Errorf("a limited token reaches %s %s", route.method, path)
			}
			for role, who := range map[auth.Role]principal{auth.RoleViewer: viewer, auth.RoleDeployer: deployer} {
				if got := rig.admits(rig.as(who, true, route.method, path)); got != (role >= route.need) {
					t.Errorf("role %v: %s %s admitted %v", role, route.method, path, got)
				}
			}
			if route.method == http.MethodPost && rig.admits(rig.as(deployer, false, route.method, path)) {
				t.Errorf("%s is admitted without a CSRF token", path)
			}
		}
	}
}
