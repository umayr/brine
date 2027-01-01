package brinetest

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/umayr/brine/internal/routines"
)

// Routines keeps routines in memory and does nothing to any stack: a run only
// changes the states that its items show.
type Routines struct {
	// Pace is how long a stack of a started run takes.
	Pace time.Duration
	// Outcome is how an item of a run ends; without it every one succeeds.
	// With routines.Running it does not end until the run is halted.
	Outcome func(routines.Run, routines.Item) (routines.State, string)
	// Broken, when set, is what List and Get answer.
	Broken error

	mu    sync.Mutex
	views []routines.View
	next  int
}

var errChanged = errors.New("the routine was changed meanwhile")

// Add keeps v as it is, in place of one with its ID.
func (f *Routines) Add(v routines.View) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.index(v.ID); i >= 0 {
		f.views[i] = copyView(v)
		return
	}
	f.views = append(f.views, copyView(v))
}

func (f *Routines) index(id string) int {
	return slices.IndexFunc(f.views, func(v routines.View) bool { return v.ID == id })
}

func copyView(v routines.View) routines.View {
	v.Runs = slices.Clone(v.Runs)
	for i := range v.Runs {
		v.Runs[i].Items = slices.Clone(v.Runs[i].Items)
	}
	return v
}

func (f *Routines) id(prefix string) string {
	f.next++
	return prefix + strconv.Itoa(f.next)
}

func (f *Routines) List() ([]routines.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Broken != nil {
		return nil, f.Broken
	}
	out := make([]routines.View, len(f.views))
	for i, v := range f.views {
		out[i] = copyView(v)
	}
	return out, nil
}

func (f *Routines) Get(_ context.Context, id string) (routines.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Broken != nil {
		return routines.View{}, f.Broken
	}
	if i := f.index(id); i >= 0 {
		return copyView(f.views[i]), nil
	}
	return routines.View{}, fs.ErrNotExist
}

func (f *Routines) Save(in routines.Routine) (routines.Routine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in.UpdatedAt = time.Now()
	if in.ID == "" {
		in.ID, in.Version = f.id("r"), 1
		f.views = append(f.views, routines.View{Routine: in})
		return in, nil
	}
	i := f.index(in.ID)
	switch {
	case i < 0:
		return in, fs.ErrNotExist
	case f.views[i].Version != in.Version:
		return in, errChanged
	}
	in.Version++
	f.views[i].Routine = in
	return in, nil
}

func (f *Routines) Delete(id string, version int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	switch {
	case i < 0:
		return fs.ErrNotExist
	case f.views[i].Version != version:
		return errChanged
	}
	f.views = slices.Delete(f.views, i, i+1)
	return nil
}

// add puts a new run first in the routine at i. f.mu is held.
func (f *Routines) add(i int, who routines.Person, continues string, items []routines.Item) routines.Run {
	run := routines.Run{ID: f.id("x"), Version: f.views[i].Version, Cause: routines.ByPerson, Person: who, Continues: continues,
		At: time.Now(), State: routines.Planned, Items: items}
	f.views[i].Runs = append([]routines.Run{run}, f.views[i].Runs...)
	f.views[i].Runs = f.views[i].Runs[:min(len(f.views[i].Runs), 10)]
	return run
}

func planned(item routines.Item) routines.Item {
	item.State, item.Reason, item.Words, item.RequestID = routines.Planned, "", "", ""
	item.Started, item.Ended, item.Changes = time.Time{}, time.Time{}, nil
	if item.Action == routines.Deploy || item.Action == routines.Update {
		item.Changes = []string{"recreate container " + item.Stack}
	}
	return item
}

func (f *Routines) Plan(_ context.Context, id string, who routines.Person) (routines.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 {
		return routines.Run{}, fs.ErrNotExist
	}
	var items []routines.Item
	for step, s := range f.views[i].Steps {
		for _, on := range s.On {
			items = append(items, planned(routines.Item{Step: step, Action: s.Action, Stack: on.Name, ID: on.Stack, Job: on.Job, OnFailure: s.OnFailure}))
		}
	}
	return f.add(i, who, "", items), nil
}

func (f *Routines) Continue(_ context.Context, id, run string, who routines.Person) (routines.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 || len(f.views[i].Runs) == 0 {
		return routines.Run{}, fs.ErrNotExist
	}
	last := f.views[i].Runs[0]
	if last.ID != run || !last.CanContinue() {
		return routines.Run{}, errChanged
	}
	var items []routines.Item
	for _, item := range last.Items {
		if !item.Settled() {
			items = append(items, planned(item))
		}
	}
	return f.add(i, who, last.ID, items), nil
}

func (f *Routines) Start(_ context.Context, id, run string, who routines.Person, allowed func() bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 {
		return fs.ErrNotExist
	}
	if len(f.views[i].Runs) == 0 || f.views[i].Runs[0].ID != run || f.views[i].Runs[0].State != routines.Planned || f.views[i].Runs[0].Person.By != who.By || !allowed() {
		return errors.New("plan the routine again before it is run")
	}
	r := &f.views[i].Runs[0]
	r.State, r.At = routines.Running, time.Now()
	if len(r.Items) > 0 {
		r.Items[0].State, r.Items[0].Started = routines.Running, r.At
	}
	go f.work(id, run)
	return nil
}

// work ends the run's running item after Pace, and starts the next, until the
// run has ended or is halted.
func (f *Routines) work(id, run string) {
	for f.step(id, run) {
	}
}

func (f *Routines) step(id, run string) bool {
	time.Sleep(f.Pace)
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 || len(f.views[i].Runs) == 0 || f.views[i].Runs[0].ID != run || f.views[i].Runs[0].State != routines.Running {
		return false
	}
	r := &f.views[i].Runs[0]
	at := slices.IndexFunc(r.Items, func(item routines.Item) bool { return item.State == routines.Running })
	if at < 0 {
		r.State, r.Ended = routines.Done, time.Now()
		return false
	}
	item := &r.Items[at]
	state, reason := routines.Succeeded, ""
	if f.Outcome != nil {
		state, reason = f.Outcome(*r, *item)
	}
	if state == routines.Running {
		return true
	}
	item.State, item.Words, item.Ended, item.RequestID = state, reason, time.Now(), f.id("q")
	stop := state != routines.Succeeded && item.OnFailure != routines.GoOn
	if !stop && at+1 < len(r.Items) {
		r.Items[at+1].State, r.Items[at+1].Started = routines.Running, time.Now()
		return true
	}
	r.State, r.Ended = routines.Done, time.Now()
	for j := range r.Items {
		if r.Items[j].State == routines.Planned {
			r.Items[j].State = routines.NotRun
		}
		if r.Items[j].State == routines.Failed {
			r.State = routines.Failed
		}
	}
	return false
}

func (f *Routines) Halt(id, run string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(id)
	if i < 0 {
		return fs.ErrNotExist
	}
	if len(f.views[i].Runs) == 0 || f.views[i].Runs[0].ID != run || !f.views[i].Runs[0].Active() {
		return errors.New("the routine is not running")
	}
	r := &f.views[i].Runs[0]
	r.State, r.Ended = routines.Stopped, time.Now()
	for j := range r.Items {
		switch r.Items[j].State {
		case routines.Planned:
			r.Items[j].State = routines.NotRun
		case routines.Running:
			r.Items[j].State = routines.Unknown
		}
	}
	return nil
}
