package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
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
	rec.Stack, rec.StackID = "app", "app"
	rec.Plan, _ = protojson.Marshal(&agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{Verb: "recreate",
		Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"},
		Fields:   []*agentapi.PlannedField{{Name: "env.MODE", Before: "value-before", After: "value-after"}}}}})
	testutil.OK(t, rig.s.deploys.Requests.Store.Save(rec))
	for role, shown := range map[auth.Role]bool{auth.RoleViewer: false, auth.RoleDeployer: true, auth.RoleOwner: true} {
		who := rig.session(t, "sso:"+role.String(), role)
		for _, path := range []string{"/stacks/local/app", "/web/stacks/local/app/host/history", "/web/stacks/local/app/host/status?request=" + rec.RequestID, "/web/stacks/local/app/host/status?in=history&request=" + rec.RequestID} {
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

// ListImages is asked for by a history that has a version to go back to.
func (h *dataHost) ListImages(context.Context, *agentapi.ListImagesRequest, ...grpc.CallOption) (*agentapi.ListImagesResponse, error) {
	return &agentapi.ListImagesResponse{}, nil
}

// A viewer sees no variables, so reads that a deploy changed some and not which.
func TestAViewerReadsThatVariablesChangedWithoutTheirNames(t *testing.T) {
	rig := newDataRig(t)
	images, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
		{Reference: "app:latest", Id: "sha256:aaaaaaaaaaaa", Services: []string{"web"}}}}})
	testutil.OK(t, err)
	var last *hostdeploy.Record
	// One that worked, and one after it that changed a variable and failed.
	for i, outcome := range []hostdeploy.Outcome{hostdeploy.OutcomeSucceeded, hostdeploy.OutcomeFailed} {
		last = hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, outcome, "workspace", "", time.Duration(-i-1)*time.Minute, "")
		last.Stack, last.StackID, last.Plan = "app", "app", images
		last.VariableDigests = map[string]string{"SIGNING_NAME": string(outcome)}
		testutil.OK(t, rig.s.deploys.Requests.Store.Save(last))
	}
	for role, named := range map[auth.Role]bool{auth.RoleViewer: false, auth.RoleDeployer: true, auth.RoleOwner: true} {
		who := rig.session(t, "sso:"+role.String(), role)
		for _, path := range []string{"/web/stacks/local/app/host/history", "/web/stacks/local/app/host/status?request=" + last.RequestID, "/web/stacks/local/app/host/status?in=history&request=" + last.RequestID} {
			r := fixtureRequest(http.MethodGet, path, "")
			r.AddCookie(who.cookie)
			w := rig.send(r)
			body := w.Body.String()
			if w.Code != http.StatusOK || !strings.Contains(body, last.RequestID) {
				t.Fatalf("%s as %s: %d %s", path, role, w.Code, body)
			}
			if got := strings.Contains(body, "SIGNING_NAME"); got && !named {
				t.Errorf("%s as %s: a variable is named", path, role)
			}
			// Only the history's copy of a record lists its changes.
			if !strings.Contains(path, "history") {
				continue
			}
			want := "<li>Variables changed</li>"
			if named {
				want = "<li>Variables changed: SIGNING_NAME</li>"
			}
			if !strings.Contains(body, want) {
				t.Errorf("%s as %s: no %s in %s", path, role, want, body)
			}
		}
	}
}
