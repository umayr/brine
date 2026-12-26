package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// A plan shows values, so a viewer reads how a deploy ended and never what it
// was to change, on every page that shows a deploy.
func TestAViewerReadsADeployWithoutItsPlan(t *testing.T) {
	rig := newDataRig(t)
	// Later than the stack was made: an earlier one would be another stack's.
	rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, hostdeploy.OutcomeFailed, "workspace", "", -2*time.Minute, "")
	rec.Stack = "app"
	rec.Plan, _ = protojson.Marshal(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{Verb: "recreate",
		Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"},
		Fields:   []*agentapi.PlannedField{{Name: "env.MODE", Before: "value-before", After: "value-after"}}}}})
	testutil.OK(t, rig.s.deploys.Requests.Store.Save(rec))
	for role, shown := range map[auth.Role]bool{auth.RoleViewer: false, auth.RoleDeployer: true, auth.RoleOwner: true} {
		who := rig.session(t, "sso:"+role.String(), role)
		for _, path := range []string{"/stacks/app", "/web/stacks/app/host/history", "/web/stacks/app/host/status?request=" + rec.RequestID, "/web/stacks/app/host/status?in=history&request=" + rec.RequestID} {
			r := fixtureRequest(http.MethodGet, path, "")
			r.AddCookie(who.cookie)
			w := rig.send(r)
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, rec.RequestID) {
				t.Fatalf("%s as %s: %d %s", path, role, w.Code, body)
			}
			if got := strings.Contains(body, "value-before") || strings.Contains(body, "value-after") || strings.Contains(body, "env.MODE"); got != shown {
				t.Errorf("%s as %s: plan shown %v", path, role, got)
			}
		}
	}
}
