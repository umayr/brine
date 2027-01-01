package main

import (
	"errors"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// fixtureRoutines gives fake routines over new stacks on alpha, whose runs
// change nothing. A run of "reports" fails there, unless it continues another,
// and one of "archive" does not end until it is stopped. "offsite" has a job.
func fixtureRoutines(d *web.Deps, fake *brinetest.Routines) error {
	alpha := ""
	for _, h := range d.Paired.List() {
		if h.Name == "alpha" {
			alpha = h.ID
		}
	}
	if alpha == "" {
		return errors.New("--routines needs --containers")
	}
	targets := map[string]routines.Target{}
	for _, name := range []string{"photos", "documents", "notes", "mail", "offsite", "reports", "archive", "shop"} {
		st, err := d.Stacks.Create(name, "// synthetic\n")
		if err != nil {
			return err
		}
		if err := d.Stacks.SetHost(st.ID, alpha); err != nil {
			return err
		}
		targets[name] = routines.Target{Stack: st.ID, Name: name, Identity: webhooks.StackID(st.ID, st.CreatedAt)}
	}
	// What Brine last deployed of offsite, which is where its job is known from.
	plan, err := protojson.Marshal(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: "example/copy:1", Services: []string{"web"}, Jobs: []string{"copy"}}}}})
	if err != nil {
		return err
	}
	sent := time.Now().UTC()
	if err := d.Deploys.Requests.Store.Save(&hostdeploy.Record{
		Version: 1, RequestID: "000000000000000000000000000000c0", Stack: "offsite", StackID: targets["offsite"].Stack, Host: alpha, Actor: "operator",
		CreatedAt: sent, SentAt: &sent, UpdatedAt: sent, Source: "workspace", Plan: plan, State: hostdeploy.StateRecorded, Outcome: hostdeploy.OutcomeSucceeded,
	}); err != nil {
		return err
	}
	fake.Pace = 700 * time.Millisecond
	fake.Outcome = func(run routines.Run, item routines.Item) (routines.State, string) {
		switch {
		case item.Stack == "reports" && run.Continues == "":
			return routines.Failed, "disk full"
		case item.Stack == "archive":
			return routines.Running, ""
		}
		return routines.Succeeded, ""
	}

	step := func(action, onFailure string, names ...string) routines.Step {
		s := routines.Step{Action: action, OnFailure: onFailure}
		for _, name := range names {
			t := targets[name]
			if action == routines.Job {
				t.Job = "copy"
			}
			s.On = append(s.On, t)
		}
		return s
	}
	took := []time.Duration{130 * time.Second, 55 * time.Second, 40 * time.Second, 85 * time.Second, 182 * time.Second}
	// ran is a run of r that ended at the time given, all done but what states says.
	ran := func(r routines.Routine, id string, at time.Time, cause routines.Cause, states map[string]routines.State) routines.Run {
		run := routines.Run{ID: id, Version: r.Version, Cause: cause, At: at, State: routines.Done}
		if cause == routines.ByPerson {
			run.Person = routines.Person{Name: "admin"}
		}
		i := 0
		for n, s := range r.Steps {
			for _, on := range s.On {
				item := routines.Item{Step: n, Action: s.Action, Stack: on.Name, ID: on.Stack, Host: "alpha", Job: on.Job, OnFailure: s.OnFailure,
					State: routines.Succeeded, Started: at, Ended: at.Add(took[i%len(took)]), RequestID: "q" + id}
				i++
				if state, ok := states[on.Name]; ok {
					item.State, item.Ended = state, time.Time{}
					if state == routines.Failed {
						item.Words, run.State = "disk full", routines.Failed
					} else {
						item.Started, item.RequestID = time.Time{}, ""
					}
					if state == routines.Running {
						run.State = routines.Running
					}
				}
				run.Items = append(run.Items, item)
			}
		}
		return run
	}
	now := time.Now()
	day := 24 * time.Hour

	nightly := routines.Routine{ID: "nightly", Name: "Nightly backup", Version: 1, Schedule: &webhooks.DailySchedule{At: "04:00", Zone: "UTC"}, Steps: []routines.Step{
		step(routines.Backup, routines.GoOn, "photos", "documents", "notes", "mail"), step(routines.Job, routines.StopHere, "offsite"),
	}}
	history := []routines.Run{ran(nightly, "n0", now.Add(-6*time.Minute), routines.BySchedule, map[string]routines.State{"documents": routines.Failed})}
	for i := 1; i < 10; i++ {
		states := map[string]routines.State{}
		if i == 3 || i == 6 {
			states["documents"] = routines.Failed
		}
		history = append(history, ran(nightly, "n"+string(rune('0'+i)), now.Add(-time.Duration(i)*day), routines.BySchedule, states))
	}
	fake.Add(routines.View{Routine: nightly, Runs: history})

	update := routines.Routine{ID: "update", Name: "Update all", Version: 1, Schedule: &webhooks.DailySchedule{At: "03:00", Day: "sun", Zone: "UTC"}, Steps: []routines.Step{
		step(routines.Update, routines.StopHere, "photos", "documents", "notes", "mail"),
	}}
	fake.Add(routines.View{Routine: update, Runs: []routines.Run{
		ran(update, "u0", now.Add(-5*day), routines.BySchedule, nil), ran(update, "u1", now.Add(-12*day), routines.BySchedule, nil),
	}})

	sync := routines.Routine{ID: "sync", Name: "Copy off site", Version: 1, Steps: []routines.Step{
		step(routines.Backup, routines.GoOn, "photos", "documents", "notes", "mail"), step(routines.Job, routines.StopHere, "offsite"),
	}}
	fake.Add(routines.View{Routine: sync, Runs: []routines.Run{
		ran(sync, "s0", now.Add(-4*time.Minute), routines.BySchedule, map[string]routines.State{"documents": routines.Failed, "mail": routines.Running, "offsite": routines.Planned}),
	}})

	fake.Add(routines.View{Routine: routines.Routine{ID: "maintenance", Name: "Before maintenance", Version: 1, Steps: []routines.Step{
		step(routines.Stop, routines.StopHere, "photos", "documents", "notes", "mail"),
	}}})
	return nil
}
