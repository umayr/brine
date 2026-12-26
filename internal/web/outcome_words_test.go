package web

import (
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// What follows the comma is only ever what the host reported.
func TestOutcomeWordsSayWhatIsLeft(t *testing.T) {
	now := timestamppb.Now()
	step := func(kind, state string) *agentapi.DeployStep {
		return &agentapi.DeployStep{Kind: kind, State: state, Start: now, End: now, Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"}}
	}
	crashed := hosttest.FailedStep("waiting", "container", "web", 1)
	job := hosttest.FailedStep("job", "job", "migrate", 1)
	for name, tc := range map[string]struct {
		outcome   hostdeploy.Outcome
		action    hostdeploy.Action
		steps     []*agentapi.DeployStep
		resources []*agentapi.ResourceResult
		want      string
	}{
		"declined":           {outcome: hostdeploy.OutcomeDeclined, want: "Deploy failed, nothing changed"},
		"in the pull":        {outcome: hostdeploy.OutcomeFailed, steps: []*agentapi.DeployStep{step("checking", "done"), step("pulling", "failed")}, want: "Deploy failed, nothing changed"},
		"crashed":            {outcome: hostdeploy.OutcomeFailed, steps: []*agentapi.DeployStep{crashed}, resources: []*agentapi.ResourceResult{result("container", "app-web", "failed")}, want: "Deploy failed, web crashed"},
		"unhealthy":          {outcome: hostdeploy.OutcomeFailed, steps: []*agentapi.DeployStep{step("health", "failed")}, want: "Deploy failed, web not healthy"},
		"a job":              {outcome: hostdeploy.OutcomeFailed, steps: []*agentapi.DeployStep{job}, want: "Deploy failed, job migrate failed"},
		"partly":             {outcome: hostdeploy.OutcomeFailed, resources: []*agentapi.ResourceResult{result("container", "a", "done"), result("container", "b", "failed")}, want: "Deploy failed, partly done"},
		"the host said none": {outcome: hostdeploy.OutcomeFailed, want: "Deploy failed"},
		"cancelled":          {outcome: hostdeploy.OutcomeCancelled, action: hostdeploy.ActionStop, want: "Stop cancelled"},
		"unknown":            {outcome: hostdeploy.OutcomeUnknown, steps: []*agentapi.DeployStep{crashed}, want: "Deploy outcome not known"},
	} {
		t.Run(name, func(t *testing.T) {
			action := tc.action
			if action == "" {
				action = hostdeploy.ActionUp
			}
			rec := hosttest.Record(hostdeploy.LocalHost, action, tc.outcome, "workspace", "", time.Minute, "")
			rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: string(tc.outcome), Steps: tc.steps, Resources: tc.resources})
			if got := outcomeWords(rec); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// An image is told by its tag and version, its ID opens, and two of one name are
// told apart.
func TestDiffNamesImages(t *testing.T) {
	refs := map[string]string{"111111111111": "example/web:1", "222222222222": "example/web:2", "333333333333": "example/web:2"}
	rec := &hostdeploy.Record{Versions: map[string]string{"222222222222": "2.4.1"}}
	for name, tc := range map[string]struct {
		field         hostField
		before, after string
		ids           []string
	}{
		"two tags":     {hostField{Name: "image_id", Before: "111111111111", After: "222222222222"}, "example/web:1", "example/web:2 · 2.4.1", []string{"111111111111", "222222222222"}},
		"one tag":      {hostField{Name: "image_id", Before: "333333333333", After: "222222222222"}, "example/web:2", "example/web:2 · 2.4.1", []string{"333333333333", "222222222222"}},
		"no name":      {hostField{Name: "image_id", Before: "444444444444", After: "555555555555"}, "444444444444", "555555555555", nil},
		"named images": {hostField{Name: "image", Before: "example/web:1", After: "example/web:2"}, "example/web:1", "example/web:2", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.field
			f.nameImages(rec, func(id string) string { return refs[hostdeploy.ShortImageID(id)] })
			if f.Before != tc.before || f.After != tc.after || !slices.Equal(f.IDs, tc.ids) {
				t.Errorf("%q to %q, IDs %q", f.Before, f.After, f.IDs)
			}
		})
	}
	same := hostField{Name: "image_id", Before: "111111111111", After: "666666666666"}
	same.nameImages(rec, func(string) string { return "example/web:1" })
	if same.Before != "example/web:1 · 111111111111" || same.After != "example/web:1 · 666666666666" {
		t.Errorf("one name: %q to %q", same.Before, same.After)
	}
}

// The row of a container says what a deploy that has not ended does to it, and
// nothing once it has.
func TestRowsFollowADeploy(t *testing.T) {
	rec := func(outcome, step, state string) *hostdeploy.Record {
		out := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, hostdeploy.Outcome(outcome), "workspace", "", time.Minute, "")
		out.Plan, _ = protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{hosttest.PlannedImage("example/web:2", "web")}}})
		out.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: outcome, Steps: []*agentapi.DeployStep{{Kind: step, State: state, Start: timestamppb.Now(), Resource: &agentapi.DeployResource{Kind: "container", Name: "app-web", Service: "web"}}}})
		return out
	}
	for name, tc := range map[string]struct {
		rec             *hostdeploy.Record
		service         string
		mark, to, doing string
	}{
		"its turn":  {rec("running", "replacing", "running"), "web", levelRunning, "2", "Replacing web"},
		"another's": {rec("running", "replacing", "running"), "db", levelOK, "", ""},
		"lost":      {rec("unknown", "replacing", "unknown"), "web", levelUnknown, "2", "Replacing web, outcome not known"},
		"ended":     {rec("succeeded", "replacing", "done"), "web", levelOK, "", ""},
		"none":      {nil, "web", levelOK, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			row := serviceRow{Service: tc.service, Version: map[string]string{"web": "1"}[tc.service], Mark: levelOK}
			row.deploying(tc.rec)
			if row.Mark != tc.mark || row.To != tc.to || row.Doing != tc.doing {
				t.Errorf("mark %q, to %q, doing %q", row.Mark, row.To, row.Doing)
			}
		})
	}
}

// A failed request offers the logs only where it left containers to read them
// from, and a rolled back one says what the host said of the failure.
func TestFailedRecordLogsAndRestoredReason(t *testing.T) {
	r := newDeployRig(t)
	view := func(steps []*agentapi.DeployStep, resources ...*agentapi.ResourceResult) *hostRecordView {
		rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, hostdeploy.OutcomeFailed, "workspace", "", time.Minute, "")
		rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Steps: steps, Resources: resources})
		return r.handler.deploys.recordView(rec, nil)
	}
	step := func(kind, state string) *agentapi.DeployStep {
		return &agentapi.DeployStep{Kind: kind, State: state}
	}
	if v := view([]*agentapi.DeployStep{step("checking", "done"), step("pulling", "failed")}); v.HasLogs {
		t.Error("logs offered where nothing changed")
	}
	partly := view([]*agentapi.DeployStep{step("checking", "done"), step("replacing", "failed")},
		result("container", "a", "done"), result("container", "b", "failed"))
	if !partly.HasLogs {
		t.Error("no logs for a deploy that left containers")
	}
	back := result("container", "web-app", "restored")
	back.Detail = "the previous container is back: port 8092 is already in use; rolled back: web restored"
	rec := hosttest.Record(hostdeploy.LocalHost, hostdeploy.ActionUp, hostdeploy.OutcomeFailed, "workspace", "", time.Minute, "")
	rec.Result, _ = protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Resources: []*agentapi.ResourceResult{back}})
	if got := restoredReason(rec); got != "Port 8092 is already in use." {
		t.Errorf("reason %q", got)
	}
}
