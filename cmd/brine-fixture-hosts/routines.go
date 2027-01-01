package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// fakeDoes is what a routine does to the fixture's stacks: it changes nothing.
// A plan of an update saves a review as a stack's own plan does. "reports" fails
// every other time it is sent and "requests" every time, "archive" takes long
// enough to be stopped, and a backup of "mail" never ends.
type fakeDoes struct {
	d       *web.Deps
	host    string
	reports *atomic.Int32
}

func requestID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// record saves a record of the stack with the plan, sent or only reviewed.
func record(d *web.Deps, host string, m routines.Target, id string, state hostdeploy.State, plan *agentapi.DeployPlan) error {
	data, err := protojson.Marshal(plan)
	if err != nil {
		return err
	}
	at := time.Now().UTC()
	rec := &hostdeploy.Record{Version: 1, RequestID: id, Stack: m.Name, StackID: m.Stack, Host: host, Actor: "operator",
		CreatedAt: at, UpdatedAt: at, Source: "workspace", Plan: data, State: state}
	if state == hostdeploy.StateRecorded {
		rec.SentAt, rec.Outcome = &at, hostdeploy.OutcomeSucceeded
	}
	return d.Deploys.Requests.Store.Save(rec)
}

func (f fakeDoes) Plan(_ context.Context, _ routines.Person, m routines.Target, it routines.Item, _ routines.Before) routines.Item {
	it.State, it.Stack, it.Host = routines.Planned, m.Name, "alpha"
	switch it.Action {
	case routines.Backup:
		it.Changes = []string{"save the stack's data"}
	case routines.Job:
		it.Changes = []string{"run job " + it.Job}
	default:
		it.Changes = []string{"recreate container " + m.Name}
		plan := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{{
			Verb: "recreate", Resource: &agentapi.DeployResource{Kind: "container", Name: m.Name, Service: "web"},
			Fields: []*agentapi.PlannedField{{Name: "image", Before: "example/" + m.Name + ":1.118.0", After: "example/" + m.Name + ":1.119.1"}},
		}}}
		id := requestID()
		if err := record(f.d, f.host, m, id, hostdeploy.StateReviewed, plan); err != nil {
			it.State, it.Words = routines.Refused, err.Error()
			return it
		}
		it.RequestID = id
	}
	return it
}

func (f fakeDoes) Maintain(ctx context.Context, who routines.Person, _ string, m routines.Target, it routines.Item, sent func(routines.Item) bool) routines.Item {
	return f.Apply(ctx, who, m, it, routines.Before{}, sent)
}

func (f fakeDoes) Apply(_ context.Context, _ routines.Person, m routines.Target, it routines.Item, _ routines.Before, sent func(routines.Item) bool) routines.Item {
	if it.RequestID == "" {
		it.RequestID = requestID()
	}
	if !sent(it) {
		it.State = routines.NotRun
		return it
	}
	pause := 700 * time.Millisecond
	switch {
	case m.Name == "archive":
		pause = 4 * time.Second
	case m.Name == "mail" && it.Action == routines.Backup:
		select {}
	}
	time.Sleep(pause)
	it.State = routines.Succeeded
	if m.Name == "documents" || m.Name == "reports" && f.reports.Add(1)%2 == 1 {
		it.State, it.Words = routines.Failed, "disk full"
	}
	if m.Name == "requests" {
		it.State, it.Words = routines.Failed, "not healthy after 2 minutes"
	}
	return it
}

func (fakeDoes) Schedule(_ context.Context, _ routines.Routine, _ routines.Target, it routines.Item, _ routines.Before, _ func(routines.Item) bool) routines.Item {
	it.State = routines.Refused
	return it
}
func (fakeDoes) Outcome(_ context.Context, it routines.Item) routines.Item { return it }
func (fakeDoes) Await(_ context.Context, it routines.Item) routines.Item   { return it }
func (fakeDoes) Resume(ctx context.Context, _ routines.Person) (context.Context, bool) {
	return ctx, true
}
func (fakeDoes) Asked(context.Context, routines.Routine, routines.Run) {}
func (fakeDoes) Discard(routines.Item)                                 {}
func (fakeDoes) Withdraw(routines.Item)                                {}
func (fakeDoes) CanSchedule() bool                                     { return true }
func (fakeDoes) Missed(context.Context, routines.Routine, string)      {}

// takes admits every scheduled step.
type takes struct{}

func (takes) Validate(context.Context, webhooks.Trigger) error { return nil }
func (takes) Execute(context.Context, webhooks.Trigger, webhooks.IncomingRequest) webhooks.TriggerResult {
	return webhooks.TriggerResult{}
}

// fixtureRoutines gives the real routines over new stacks on alpha, with a
// history, whose runs change nothing. "offsite" has a job, and "asks" waits for
// an answer. A viewer, "vera", can sign in at address.
func fixtureRoutines(d *web.Deps, eng *hosttest.Engine, address string) error {
	// The people file is not read through a link, which a temporary folder may be.
	dir, err := filepath.EvalSymlinks(d.DataDir)
	if err != nil {
		return err
	}
	if err := brinetest.People(d.Auth, dir, address, func(issuer string) string {
		return `{"people": [{"handle": "sso:vera", "issuer": "` + issuer + `", "sub": "vera", "name": "Vera", "email": "vera@example.com", "email_verified": true, "role": "viewer", "had": true, "seen": "2026-01-02T03:04:05Z"}], "tokens": []}`
	}); err != nil {
		return err
	}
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
	for _, name := range []string{"photos", "documents", "notes", "mail", "offsite", "reports", "archive", "shop", "requests"} {
		st, err := d.Stacks.Create(name, "// synthetic\n")
		if err != nil {
			return err
		}
		if err := d.Stacks.SetHost(st.ID, alpha); err != nil {
			return err
		}
		targets[name] = routines.Target{Stack: st.ID, Name: name, Identity: webhooks.StackID(st.ID, st.CreatedAt)}
	}
	// Some of them run, for Stop all on alpha's page.
	for _, name := range []string{"photos", "documents", "notes"} {
		eng.Add(managed(ctr(name+"-web-1", "example/"+name+":1", "running", "Up 3 hours"), name, "web"))
	}
	// What Brine last deployed of offsite, which is where its job is known from.
	jobs := &agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: "example/copy:1", Services: []string{"web"}, Jobs: []string{"copy"}}}}}
	if err := record(d, alpha, targets["offsite"], requestID(), hostdeploy.StateRecorded, jobs); err != nil {
		return err
	}
	hooks, err := webhooks.Open(webhooks.Config{Directory: filepath.Join(d.DataDir, "webhooks"), EncryptionKey: bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		return err
	}
	d.Webhooks, d.Triggers = hooks, takes{}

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
	// ran is a run of r at the time given, all done but for the stack failed.
	ran := func(r routines.Routine, id string, at time.Time, failed string) *routines.Run {
		run := &routines.Run{ID: id, Version: r.Version, Cause: routines.BySchedule, At: at, State: routines.Done}
		i := 0
		for n, s := range r.Steps {
			for _, on := range s.On {
				item := routines.Item{Step: n, Action: s.Action, Stack: on.Name, ID: on.Stack, Host: "alpha", Job: on.Job, OnFailure: s.OnFailure,
					State: routines.Succeeded, Started: at, Ended: at.Add(took[i%len(took)]), RequestID: "req_" + id}
				i++
				if on.Name == failed {
					item.State, item.Ended, item.Words, run.State = routines.Failed, time.Time{}, "disk full", routines.Failed
				}
				run.Items = append(run.Items, item)
			}
		}
		return run
	}
	type kept struct {
		Routine routines.Routine `json:"routine"`
		Runs    []*routines.Run  `json:"runs,omitempty"`
	}
	now := time.Now().UTC()
	day := 24 * time.Hour

	nightly := routines.Routine{ID: "nightly", Name: "Nightly backup", Version: 1, Schedule: &webhooks.DailySchedule{At: "04:00", Zone: "UTC"}, Steps: []routines.Step{
		step(routines.Backup, routines.GoOn, "photos", "documents", "notes", "mail"), step(routines.Job, routines.StopHere, "offsite"),
	}}
	history := []*routines.Run{ran(nightly, "n0", now.Add(-6*time.Minute), "documents")}
	for i := 1; i < 10; i++ {
		failed := ""
		if i == 3 || i == 6 {
			failed = "documents"
		}
		history = append(history, ran(nightly, "n"+string(rune('0'+i)), now.Add(-time.Duration(i)*day), failed))
	}
	update := routines.Routine{ID: "update", Name: "Update all", Version: 1, Schedule: &webhooks.DailySchedule{At: "03:00", Day: "sun", Zone: "UTC"}, Steps: []routines.Step{
		step(routines.Update, routines.StopHere, "photos", "documents", "notes", "mail"),
	}}
	who := routines.Person{By: auth.LocalOwner, Name: "admin", Via: "cookie"}
	asks := routines.Routine{ID: "asks", Name: "Weekly updates", Version: 1, Steps: []routines.Step{
		step(routines.Update, routines.Ask, "photos", "documents", "requests", "notes"),
	}}
	waiting := ran(asks, "a0", now.Add(-5*time.Minute), "")
	waiting.State, waiting.Cause, waiting.Person = routines.Asking, routines.ByPerson, who
	waiting.Question = routines.Question{Number: 1, Item: 2}
	waiting.Items[2].State, waiting.Items[2].Words, waiting.Items[2].Ended = routines.Failed, "not healthy after 2 minutes", time.Time{}
	waiting.Items[3] = routines.Item{Action: routines.Update, Stack: "notes", ID: waiting.Items[3].ID, Host: "alpha", OnFailure: routines.Ask, State: routines.Planned}
	data, err := json.Marshal([]kept{
		{asks, []*routines.Run{waiting}},
		{nightly, history},
		{update, []*routines.Run{ran(update, "u0", now.Add(-5*day), ""), ran(update, "u1", now.Add(-12*day), "")}},
		{Routine: routines.Routine{ID: "sync", Name: "Copy off site", Version: 1, Steps: []routines.Step{
			step(routines.Backup, routines.GoOn, "photos", "documents", "notes", "mail"), step(routines.Job, routines.StopHere, "offsite"),
		}}},
		{Routine: routines.Routine{ID: "maintenance", Name: "Before maintenance", Version: 1, Steps: []routines.Step{
			step(routines.Stop, routines.StopHere, "photos", "documents", "notes", "mail"),
		}}},
	})
	if err != nil {
		return err
	}
	path := filepath.Join(d.DataDir, "fixture-routines.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	d.Routines = routines.Open(path, fakeDoes{d: d, host: alpha, reports: new(atomic.Int32)})

	// One run is under way for as long as the fixture lives.
	run, err := d.Routines.Plan(context.Background(), "sync", who)
	if err != nil {
		return err
	}
	d.Routines.Wait()
	return d.Routines.Start(context.Background(), "sync", run.ID, who, func() bool { return true })
}
