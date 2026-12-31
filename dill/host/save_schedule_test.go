package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// scheduled writes saveRecipe with api and db saved as given: the body of a
// schedule, or "" for none.
func (r *upRig) scheduled(api, db string) {
	r.t.Helper()
	recipe := saveRecipe
	for after, schedule := range map[string]string{
		`snapshot { image = "tool"; save { read("env:API_SAVE") }`: api,
		`snapshot { image = "tool"; save { "dump" }`:               db,
	} {
		if schedule != "" {
			recipe = strings.Replace(recipe, after, after+"; schedule { "+schedule+" }", 1)
		}
	}
	r.write("app/main.pkl", recipe)
}

func (r *upRig) saves() []host.DeployedSave {
	r.t.Helper()
	list, err := r.h.Jobs(context.Background(), "app")
	if err != nil {
		r.t.Fatal(err, detailOf(err))
	}
	return list.Saves
}

func (r *upRig) containers() (out []string) {
	for _, c := range r.engine.containers {
		out = append(out, c.name+" "+c.id)
	}
	slices.Sort(out)
	return out
}

// A change of only a schedule of a save is planned and noted. It saves nothing
// and replaces nothing.
func TestAScheduleOfASaveIsPlannedAndListed(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	before := r.containers()
	none := []host.DeployedSave{{Service: "api"}, {Service: "db"}}
	if got := r.saves(); !slices.Equal(got, none) {
		t.Fatalf("%+v", got)
	}
	added := func(services ...string) (out []host.PlanSaveSchedule) {
		for _, s := range services {
			out = append(out, host.PlanSaveSchedule{Service: s, Change: host.JobAdded})
		}
		return out
	}
	for _, step := range []struct {
		api, db string
		changes []host.PlanSaveSchedule
		want    [2]host.JobSchedule
	}{
		{`at = "03:00"`, "", added("api"), [2]host.JobSchedule{{At: "03:00"}}},
		{`every = 30.min`, `at = "07:40"; day = "sunday"; zone = "Europe/Berlin"`,
			[]host.PlanSaveSchedule{{Service: "api", Change: host.JobChanged}, {Service: "db", Change: host.JobAdded}},
			[2]host.JobSchedule{{Every: 30 * time.Minute}, {At: "07:40", Day: "sunday", Zone: "Europe/Berlin"}}},
		{`every = 6.h; at = "02:15"`, `at = "07:40"; day = "sunday"; zone = "Europe/Berlin"`,
			[]host.PlanSaveSchedule{{Service: "api", Change: host.JobChanged}},
			[2]host.JobSchedule{{Every: 6 * time.Hour, At: "02:15"}, {At: "07:40", Day: "sunday", Zone: "Europe/Berlin"}}},
		{"", "", []host.PlanSaveSchedule{{Service: "api", Change: host.JobRemoved}, {Service: "db", Change: host.JobRemoved}},
			[2]host.JobSchedule{}},
	} {
		was := r.saves()
		r.scheduled(step.api, step.db)
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		if !slices.Equal(plan.SaveSchedules, step.changes) || len(plan.Snapshots) != 0 || len(plan.Jobs) != 0 {
			t.Fatalf("%+v %+v %+v", plan.SaveSchedules, plan.Snapshots, plan.Jobs)
		}
		if got := r.saves(); !slices.Equal(got, was) {
			t.Fatal("a plan changed what was noted: ", got)
		}
		events := r.watch(nil)
		r.up()
		// An up starts what may not run; it stops nothing and saves nothing.
		if got := events(); slices.ContainsFunc(got, func(e string) bool { return !strings.HasPrefix(e, "start ") }) {
			t.Fatal(got)
		}
		want := []host.DeployedSave{{Service: "api", Schedule: step.want[0]}, {Service: "db", Schedule: step.want[1]}}
		if got := r.saves(); !slices.Equal(got, want) {
			t.Fatalf("%+v, want %+v", got, want)
		}
		if after, err := r.plan(); err != nil || after.SaveSchedules != nil {
			t.Fatal(after.SaveSchedules, err)
		}
	}
	if after := r.containers(); !slices.Equal(before, after) {
		t.Fatalf("a change of schedule replaced containers: %q, then %q", before, after)
	}
	if got := r.snapshots(); len(got) != 0 {
		t.Fatal("something was saved: ", got)
	}
}

// How a service is saved is noted too, and is no change of its schedule.
func TestSaveWhileIsNoted(t *testing.T) {
	t.Parallel()
	r := saveRig(t)
	r.vars["API_WHILE"] = "running"
	r.scheduled(`at = "03:00"`, "")
	r.up()
	want := []host.DeployedSave{{Service: "api", Schedule: host.JobSchedule{At: "03:00"}, WhileRunning: true}, {Service: "db"}}
	if got := r.saves(); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	r.vars["API_WHILE"] = "stopped"
	if plan, err := r.plan(); err != nil || plan.SaveSchedules != nil {
		t.Fatal(plan.SaveSchedules, err)
	}
}

// A record that an earlier release wrote has no saves, and is no error.
func TestARecordWithoutSaves(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	kept, err := r.h.ReadKeptJobs("app")
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal([]byte(kept), &file); err != nil {
		t.Fatal(err)
	}
	deployed := file["deployed"].(map[string]any)
	if deployed["saves"] == nil {
		t.Fatal(kept)
	}
	delete(deployed, "saves")
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.h.WriteKeptJobs("app", data); err != nil {
		t.Fatal(err)
	}
	list, err := r.h.Jobs(context.Background(), "app")
	if err != nil || !list.Known || list.Saves != nil {
		t.Fatal(list, err)
	}
	if plan, err := r.plan(); err != nil || plan.SaveSchedules != nil {
		t.Fatal(plan.SaveSchedules, err)
	}
	r.scheduled("", `at = "03:00"`)
	want := []host.PlanSaveSchedule{{Service: "db", Change: host.JobAdded}}
	if plan, err := r.plan(); err != nil || !slices.Equal(plan.SaveSchedules, want) {
		t.Fatal(plan.SaveSchedules, err)
	}
}

// Of services that have a schedule, a save takes those it names, and refuses
// one without a block or that there is not before it does anything.
func TestSaveOfScheduledServices(t *testing.T) {
	t.Parallel()
	r := saveRig(t)
	r.scheduled(`at = "03:00"`, `every = 6.h`)
	r.up()
	good := r.saveRequest("db")
	plan := r.savePlan(good)
	for _, name := range []string{"web", "gone"} {
		events := r.watch(nil)
		request := r.saveRequest("db", name)
		res, err := r.applySave(context.Background(), request, plan)
		if res.Outcome != host.OutcomeDeclined || err == nil {
			t.Fatal(name, res, err)
		}
		if reason, detail := reasonDetail(t, err); reason != host.ReasonInvalidRequest || !strings.Contains(detail, name) {
			t.Error(name, reason, detail)
		}
		wantEvents(t, events())
	}
	events := r.watch(nil)
	res, err := r.applySave(context.Background(), good, plan)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	wantEvents(t, events(), "stop db", "run db", "start db")
	var saved []string
	for _, s := range r.snapshots() {
		saved = append(saved, fmt.Sprint(s.Service, " ", s.State))
	}
	if !slices.Equal(saved, []string{"db saved"}) {
		t.Fatal(saved)
	}
}

// Taking the stack away forgets its saves with its jobs.
func TestADownForgetsTheSaves(t *testing.T) {
	t.Parallel()
	r := upSaveRig(t)
	request := host.Request{Action: host.Down, Stack: "app",
		Recipe: &host.Recipe{Root: r.root, Entrypoint: "app/main.pkl", BindRoot: r.bindRoot, Variables: r.vars}}
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	res, err := r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	if got := r.saves(); got != nil {
		t.Fatal(got)
	}
}
