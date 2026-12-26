package hostdeploy

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

// A job runs again with the image its container ran, or without one with the
// image the plan found for it; a job that pulls each time has no such image.
func TestRecordedImagesOfJobs(t *testing.T) {
	t.Parallel()
	record := func(images []*agentapi.PlannedImage, more ...*agentapi.ResourceResult) *Record {
		t.Helper()
		plan, err := protojson.Marshal(&agentapi.DeployPlan{
			Images: &agentapi.PlanImages{Items: images},
			Hooks:  []*agentapi.PlannedHook{{Phase: "beforeUp", Job: "migrate"}, {Phase: "beforeUp", Job: "byhand", Manual: true}},
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := protojson.Marshal(&agentapi.DeployResult{Resources: append([]*agentapi.ResourceResult{
			{Resource: &agentapi.DeployResource{Kind: "container", Name: "s-web", Service: "web"}, Verb: "none", State: "done", ImageId: "sha256:ran"},
		}, more...)})
		if err != nil {
			t.Fatal(err)
		}
		return &Record{Plan: plan, Result: result}
	}
	web := &agentapi.PlannedImage{Reference: "app:1", Pull: "missing", Id: "sha256:planned", Services: []string{"web"}, Jobs: []string{"migrate"}}
	services, jobs, err := recordedImages(record([]*agentapi.PlannedImage{web,
		{Reference: "tool:1", Pull: "missing", Id: "sha256:tool", Jobs: []string{"byhand"}},
	}))
	if err != nil || services["web"] != "sha256:ran" || jobs["migrate"] != "sha256:planned" || jobs["byhand"] != "sha256:tool" {
		t.Fatalf("%v %v %v", services, jobs, err)
	}
	ran := &agentapi.ResourceResult{Resource: &agentapi.DeployResource{Kind: "job", Name: "migrate"}, Verb: "run", State: "done", ImageId: "sha256:job"}
	if _, jobs, err = recordedImages(record([]*agentapi.PlannedImage{web}, ran)); err != nil || jobs["migrate"] != "sha256:job" {
		t.Fatalf("%v %v", jobs, err)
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
	t.Parallel()
	at := func(id string, outcome Outcome, action Action, minute int) *Record {
		return &Record{RequestID: id, State: StateRecorded, Outcome: outcome, Action: action, CreatedAt: time.Unix(int64(minute)*60, 0)}
	}
	got := RunningNow([]*Record{at("a", OutcomeSucceeded, "up", 1), at("b", OutcomeFailed, "up", 2), at("c", OutcomeDeclined, "up", 3), at("d", OutcomeSucceeded, ActionJob, 4)})
	if got == nil || got.RequestID != "b" {
		t.Fatalf("%+v", got)
	}
	// A restart, a stop, and a failure that left the containers as they were do
	// not change which version runs. One that did change something does.
	failed := func(id string, minute int, result string) *Record {
		r := at(id, OutcomeFailed, "up", minute)
		r.Result = []byte(result)
		return r
	}
	records := []*Record{
		at("back", OutcomeSucceeded, "up", 1),
		at("e", OutcomeSucceeded, ActionRestart, 2),
		at("f", OutcomeSucceeded, ActionStop, 3),
		failed("g", 4, `{"resources":[{"state":"not_attempted"}]}`),
	}
	if got := RunningNow(records); got == nil || got.RequestID != "back" {
		t.Fatalf("%+v", got)
	}
	rolled := failed("h", 5, `{"resources":[{"state":"done"},{"state":"restored"}]}`)
	rolled.Request = []byte(`{"rollback":true}`)
	if got := RunningNow(append(records, rolled)); got.RequestID != "back" {
		t.Fatalf("rolled back: %+v", got)
	}
	if got := RunningNow(append(records, failed("i", 6, `{"resources":[{"state":"done"}]}`))); got.RequestID != "i" {
		t.Fatalf("partial: %+v", got)
	}
}

// Changed variables are named without their values, and an older record that
// cannot tell says so.
func TestChangedVariables(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir())
	record := func(values map[string]string, each bool) *Record {
		t.Helper()
		digest := func(v map[string]string) string {
			d, err := s.Digest(v)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		r := &Record{VariablesDigest: digest(values)}
		if each {
			r.VariableDigests = map[string]string{}
			for k, v := range values {
				r.VariableDigests[k] = digest(map[string]string{k: v})
			}
		}
		return r
	}
	old := map[string]string{"KEPT": "1", "EDITED": "1", "REMOVED": "1"}
	now := record(map[string]string{"KEPT": "1", "EDITED": "2", "ADDED": "1"}, true)
	if names, known := s.ChangedVariables(record(old, true), now); !known || !slices.Equal(names, []string{"ADDED", "EDITED", "REMOVED"}) {
		t.Fatal(names, known)
	}
	if names, known := s.ChangedVariables(record(old, false), now); known || names != nil {
		t.Fatal(names, known)
	}
	if names, known := s.ChangedVariables(record(nil, false), now); !known || len(names) != 3 {
		t.Fatal(names, known)
	}
	if names, known := s.ChangedVariables(record(old, false), record(old, true)); !known || names != nil {
		t.Fatal(names, known)
	}
}

// Going back needs the images the deploy ran. A list that cannot be read rules
// nothing out: Dill's plan does that.
func TestGoBackNeedsTheImages(t *testing.T) {
	t.Parallel()
	record := &Record{Host: "h1", EngineID: "e", State: StateRecorded, Outcome: OutcomeSucceeded, SnapshotID: "s", ArchiveDigest: "d",
		Plan:   encode(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Services: []string{"web"}}}}}),
		Result: encode(&agentapi.DeployResult{Resources: []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "container", Service: "web"}, State: "done", ImageId: "sha256:ran"}}})}
	g := &GoBacks{host: "h1", engine: "e", snapshots: map[string]string{"s": "d"}}
	for _, images := range []ImagePresence{nil, {"ran": true}} {
		g.images = images
		if _, _, err := g.Images(record); err != nil {
			t.Fatal(images, err)
		}
	}
	g.images = ImagePresence{"other": true}
	if _, _, err := g.Images(record); err == nil || !strings.Contains(err.Error(), "no longer has the image") {
		t.Fatal(err)
	}
}
