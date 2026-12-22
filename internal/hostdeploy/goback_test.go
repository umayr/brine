package hostdeploy

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

// A job runs again with the image a service of the same image ran, or the one
// the plan found for it; a job that pulls each time has neither.
func TestRecordedImagesOfJobs(t *testing.T) {
	record := func(images []*agentapi.PlannedImage) *Record {
		t.Helper()
		plan, err := protojson.Marshal(&agentapi.DeployPlan{
			Images: &agentapi.PlanImages{Items: images},
			Hooks:  []*agentapi.PlannedHook{{Phase: "beforeUp", Job: "migrate"}, {Phase: "beforeUp", Job: "byhand", Manual: true}},
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := protojson.Marshal(&agentapi.DeployResult{Resources: []*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "container", Name: "s-web", Service: "web"}, Verb: "none", State: "done", ImageId: "sha256:ran"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return &Record{Plan: plan, Result: result}
	}
	web := &agentapi.PlannedImage{Reference: "app:1", Pull: "missing", Id: "sha256:planned", Services: []string{"web"}, Jobs: []string{"migrate"}}
	services, jobs, err := recordedImages(record([]*agentapi.PlannedImage{web,
		{Reference: "tool:1", Pull: "missing", Id: "sha256:tool", Jobs: []string{"byhand"}},
	}))
	if err != nil || services["web"] != "sha256:ran" || jobs["migrate"] != "sha256:ran" || jobs["byhand"] != "sha256:tool" {
		t.Fatalf("%v %v %v", services, jobs, err)
	}

	web.Jobs = nil
	for _, image := range []*agentapi.PlannedImage{
		{Reference: "tool:1", Pull: "always", Id: "sha256:tool", Jobs: []string{"migrate"}},
		{Reference: "tool:1", Pull: "missing", Jobs: []string{"migrate"}},
	} {
		if _, _, err := recordedImages(record([]*agentapi.PlannedImage{web, image})); err == nil || !strings.Contains(err.Error(), "job migrate") {
			t.Fatalf("%v: %v", image, err)
		}
	}
}

func TestRunningNow(t *testing.T) {
	at := func(id, outcome, action string, minute int) *Record {
		return &Record{RequestID: id, State: StateRecorded, Outcome: outcome, Action: action, CreatedAt: time.Unix(int64(minute)*60, 0)}
	}
	got := RunningNow([]*Record{at("a", OutcomeSucceeded, "up", 1), at("b", OutcomeFailed, "up", 2), at("c", OutcomeDeclined, "up", 3), at("d", OutcomeSucceeded, ActionJob, 4)})
	if got == nil || got.RequestID != "b" {
		t.Fatalf("%+v", got)
	}
}
