package web

import (
	"reflect"
	"testing"
	"time"

	"github.com/umayr/brine/internal/findings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

func deployedAs(t *testing.T, at time.Duration, revision string, vars map[string]string, versions map[string]string, images ...*agentapi.PlannedImage) *hostdeploy.Record {
	t.Helper()
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: images}})
	if err != nil {
		t.Fatal(err)
	}
	return &hostdeploy.Record{Stack: "web", StackID: "web", CreatedAt: attentionNow.Add(at), State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded,
		Source: "git", Revision: revision, VariableDigests: vars, Versions: versions, Plan: plan}
}

// A request's row says what differs from the deploy before it: images by
// service, the commit and that variables differ, with their names apart.
func TestHistorySaysWhatChanged(t *testing.T) {
	t.Parallel()
	image := func(service, ref, id string) *agentapi.PlannedImage {
		return &agentapi.PlannedImage{Reference: ref, Id: id, Services: []string{service}}
	}
	first := deployedAs(t, -3*time.Hour, "1111111aaaa", map[string]string{"TOKEN": "d1", "OLD": "d2"}, map[string]string{"aaaaaaaaaaaa": "1.0"},
		image("app", "app:latest", "sha256:aaaaaaaaaaaa1111"), image("db", "postgres:16", "sha256:cccccccccccc1111"))
	second := deployedAs(t, -2*time.Hour, "2222222bbbb", map[string]string{"TOKEN": "d9"}, map[string]string{"bbbbbbbbbbbb": "1.1"},
		image("app", "app:latest", "sha256:bbbbbbbbbbbb1111"), image("db", "postgres:17", "sha256:dddddddddddd1111"))
	records := []*hostdeploy.Record{second, first}

	got, names := changesOf(first, records)
	if want := []string{"Commit 1111111", "app: app:latest", "db: postgres:16"}; !reflect.DeepEqual(got, want) || names != nil {
		t.Errorf("first: %q %q, want %q", got, names, want)
	}
	want := []string{"Commit 1111111 → 2222222", "app: app:latest, image 1.0 → 1.1", "db: postgres:16 → postgres:17", "Variables changed"}
	if got, names := changesOf(second, records); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(names, []string{"OLD", "TOKEN"}) {
		t.Errorf("second: %q %q, want %q", got, names, want)
	}
	if got := goBackName(first, records); got != "commit 1111111" {
		t.Errorf("go back: %q", got)
	}
	first.Revision, second.Revision = "", ""
	if got := goBackName(first, records); got != "app:latest 1.0, postgres:16" {
		t.Errorf("go back without a commit: %q", got)
	}
}

func TestHistoryNamesJobsThatChanged(t *testing.T) {
	t.Parallel()
	image := &agentapi.PlannedImage{Reference: "app:1", Id: "sha256:aaaaaaaaaaaa1111", Services: []string{"app"}}
	first, second := deployedAs(t, -3*time.Hour, "", nil, nil, image), deployedAs(t, -2*time.Hour, "", nil, nil, image)
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{image}}, Jobs: []*agentapi.PlannedJob{{Job: "scan", Change: "changed"}},
		SaveSchedules: []*agentapi.PlannedSaveSchedule{{Service: "db", Change: "added"}}})
	if err != nil {
		t.Fatal(err)
	}
	second.Plan = plan
	if got, _ := changesOf(second, []*hostdeploy.Record{second, first}); !reflect.DeepEqual(got, []string{"job scan: changed", "save schedule db: added"}) {
		t.Errorf("got %q", got)
	}
}

// With no commit or image to name it by, the version is the entry's own, whose
// time the page shows as it shows every time.
func TestGoBackNamesNoAbsoluteTime(t *testing.T) {
	t.Parallel()
	rec := &hostdeploy.Record{CreatedAt: time.Date(2026, 12, 23, 19, 27, 0, 0, time.UTC)}
	if got := goBackName(rec, nil); got != "this version" {
		t.Fatalf("got %q", got)
	}
}

// A version no revision names is told by its time, which pages show as they show
// every other: they cut the words there.
func TestEarlierVersionWordsAreDated(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 23, 19, 27, 0, 0, time.UTC)
	what := findings.EarlierWhat(&hostdeploy.Record{GoBack: "x", GoBackFrom: &at})
	got := dated("Deploy of " + what + " failed")
	if len(got) != 2 || got[0].Text != "Deploy of the version deployed " || !got[0].At.Equal(at) || got[1].Text != " failed" {
		t.Fatalf("%q: %+v", what, got)
	}
	if got := dated("Saved 2026-12-23 19:27 UTC"); len(got) != 1 {
		t.Fatalf("%+v", got)
	}
}
