// Package runs keeps saved runs, one action over several stacks in order, and
// what each execution of one did. It does no work of its own: every step is an
// ordinary request of its stack, made through Steps, and a run keeps only the
// order and each step's request ID.
package runs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/webhooks"
)

// The actions a run can have.
const (
	Deploy  = "deploy" // a plan of the stack's files, applied
	Update  = "update"
	Restart = "restart"
	Stop    = "stop" // goes through its stacks from the last to the first
	Start   = "start"
	Backup  = "backup"
)

// Bounds. The whole file is rewritten at every change, which these keep small.
const (
	MaxRuns   = 20
	MaxStacks = 50
	// history is how many executions of a run are kept.
	history = 10
)

// The states of an execution.
const (
	Planning    = "planning"
	Planned     = "planned" // every step is planned and none was sent
	Blocked     = "blocked" // a step could not be planned, so none can be sent
	Running     = "running"
	Done        = "done"
	Stopped     = "stopped"
	Interrupted = "interrupted" // Brine stopped in the middle
	// Skipped is a scheduled time that passed without a run, and a step of an
	// update that leaves its stack stopped.
	Skipped = "skipped"
)

// The states of a step, besides Planned and Running.
const (
	Pending   = "pending"
	UpToDate  = "up_to_date" // nothing newer, so nothing is sent
	Succeeded = "succeeded"
	Failed    = "failed"
	Refused   = "refused"
	Waiting   = "waiting" // for a second person
	Unknown   = "unknown"
	NotRun    = "not_run"
)

var (
	ErrNotFound = errors.New("there is no such run")
	ErrActive   = errors.New("the run is planning or running")
	ErrChanged  = errors.New("the run changed since this was shown")
	ErrFull     = fmt.Errorf("Brine keeps at most %d runs", MaxRuns)
	// ErrNotPlanned is an execution that cannot be started: it is not a fresh
	// review of the run by this person.
	ErrNotPlanned = errors.New("this plan cannot be started; plan the run again")
	errStorage    = errors.New("the saved runs cannot be read or written")
	errStopping   = errors.New("Brine is stopping")
)

// Invalid is why a run cannot be saved, in a sentence.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Member is one stack of a run. StackID tells it from a later stack of the
// same name, and TargetID is where it deployed when the run was saved, which a
// scheduled step never leaves.
type Member struct {
	Stack    string `json:"stack"`
	StackID  string `json:"stack_id"`
	TargetID string `json:"target_id,omitempty"`
}

// Run is a saved run.
type Run struct {
	ID        string                  `json:"id"`
	Name      string                  `json:"name"`
	Action    string                  `json:"action"`
	Stacks    []Member                `json:"stacks"`
	Schedule  *webhooks.DailySchedule `json:"schedule,omitempty"`
	Version   int                     `json:"version"`
	UpdatedAt time.Time               `json:"updated_at"`
}

// Order is the stacks in the order an execution goes through them.
func (r Run) Order() []Member {
	if r.Action != Stop {
		return r.Stacks
	}
	out := slices.Clone(r.Stacks)
	slices.Reverse(out)
	return out
}

// Step is one stack's part of an execution.
type Step struct {
	Stack string `json:"stack"`
	Host  string `json:"host,omitempty"`
	State string `json:"state"`
	// Reason is a fixed word, and Words what the stack's page would say of it.
	Reason string `json:"reason,omitempty"`
	Words  string `json:"words,omitempty"`
	// RequestID names the stack's own record of the request: a deploy's, or
	// that of a queued request ("req_…").
	RequestID string `json:"request_id,omitempty"`
	// Changes is what the reviewed plan would do, by resource, without values.
	Changes []string `json:"changes,omitempty"`
	// Crashed is set on an update of a stack that had crashed.
	Crashed bool `json:"crashed,omitempty"`
	// Job and Grant are the backup job reviewed and its schedule's version.
	Job   string `json:"job,omitempty"`
	Grant int64  `json:"grant,omitempty"`
}

// Person is who plans and starts an execution by hand.
type Person struct {
	// By is auth.Who's name, and Name and Via what the audit log records.
	By, Name, Via string
	// Below is the role of an account below owner.
	Below string
}

// Execution is one time a run was planned or run.
type Execution struct {
	ID         string    `json:"id"`
	RunVersion int       `json:"run_version"`
	Action     string    `json:"action"`
	Scheduled  bool      `json:"scheduled,omitempty"`
	Person     Person    `json:"person,omitzero"`
	At         time.Time `json:"at"`
	Ended      time.Time `json:"ended,omitzero"`
	State      string    `json:"state"`
	Reason     string    `json:"reason,omitempty"`
	Steps      []Step    `json:"steps"`
}

// settled is a step that lets the run go on.
func (s Step) settled() bool {
	return s.State == Succeeded || s.State == UpToDate || s.State == Skipped
}

// Active reports whether Brine is working on it.
func (e Execution) Active() bool { return e.State == Planning || e.State == Running }

// Steps makes each step of a run the ordinary request of its stack.
type Steps interface {
	// Plan plans one step of a run started by hand and sends nothing. The step
	// comes back Planned, UpToDate, Skipped or Refused.
	Plan(ctx context.Context, who Person, action string, m Member) Step
	// Apply sends a planned step if its plan is still the one reviewed, and
	// waits for how it ends. sent is called once the request has an ID, before
	// the wait where it can be.
	Apply(ctx context.Context, who Person, action string, m Member, s Step, sent func(id string)) Step
	// Schedule queues one step as a schedule of its stack would and waits for
	// it. It returns a Running step when ctx ends first.
	Schedule(ctx context.Context, run Run, m Member, sent func(id string)) Step
	// Outcome reads what became of a step's request since it was last seen.
	Outcome(ctx context.Context, s Step) Step
	// CanSchedule reports whether Brine runs schedules.
	CanSchedule() bool
	// Missed says that a scheduled time of the run passed without it.
	Missed(ctx context.Context, run Run, reason string)
}

type saved struct {
	Run Run `json:"run"`
	// Slot is the local date of the newest scheduled time dealt with.
	Slot string `json:"slot,omitempty"`
	// Executions are newest first.
	Executions []*Execution `json:"executions,omitempty"`
}

// Service keeps the runs in one private file and works through their
// executions.
type Service struct {
	path  string
	steps Steps
	now   func() time.Time

	mu sync.Mutex
	// all is nil when the file could not be read; nothing is then run or saved.
	all    []*saved
	broken bool

	// life ends when Brine stops: no further step starts after that.
	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

// Open reads the runs kept at path. An execution an earlier Brine did not
// finish is interrupted and never goes on. A file that cannot be read is
// reported by every call, never taken for no runs.
func Open(path string, steps Steps) *Service {
	s := &Service{path: path, steps: steps, now: time.Now}
	s.life, s.stop = context.WithCancel(context.Background())
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil, json.Unmarshal(data, &s.all) != nil:
		s.all, s.broken = nil, true
		return s
	}
	for _, r := range s.all {
		for _, e := range r.Executions {
			if e.Active() {
				interrupt(e, s.now())
			}
		}
	}
	return s
}

// interrupt ends an execution Brine will not go on with. The step in flight
// stays Running until its request says how it ended.
func interrupt(e *Execution, now time.Time) {
	e.State, e.Ended = Interrupted, now.UTC()
	for i := range e.Steps {
		if st := &e.Steps[i]; st.State == Pending || st.State == Planned || (st.State == Running && st.RequestID == "") {
			st.State = NotRun
		}
	}
}

// Stop starts no further step. What is in flight is left to Brine's drain.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
}

// Wait is for tests: it returns when nothing is being worked on.
func (s *Service) Wait() { s.wg.Wait() }

// write saves what is kept. Callers hold s.mu.
func (s *Service) write() error {
	if s.broken {
		return errStorage
	}
	data, err := json.Marshal(s.all)
	if err != nil {
		return errStorage
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".runs-*")
	if err != nil {
		return errStorage
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err != nil || cerr != nil {
		return errStorage
	}
	if os.Rename(tmp.Name(), s.path) != nil {
		return errStorage
	}
	return nil
}

func (s *Service) find(id string) (*saved, error) {
	if s.broken {
		return nil, errStorage
	}
	for _, r := range s.all {
		if r.Run.ID == id {
			return r, nil
		}
	}
	return nil, ErrNotFound
}

// View is a run with its executions, newest first.
type View struct {
	Run
	Executions []Execution `json:"executions"`
}

func (r *saved) view() View {
	v := View{Run: r.Run, Executions: make([]Execution, len(r.Executions))}
	for i, e := range r.Executions {
		v.Executions[i] = *e
		v.Executions[i].Steps = slices.Clone(e.Steps)
	}
	return v
}

// Active reports whether the run is being planned or run.
func (v View) Active() bool {
	return slices.ContainsFunc(v.Executions, Execution.Active)
}

// List is every run, by name.
func (s *Service) List() ([]View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return nil, errStorage
	}
	out := make([]View, len(s.all))
	for i, r := range s.all {
		out[i] = r.view()
	}
	slices.SortFunc(out, func(a, b View) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Get is one run. A step that was in flight when its execution ended is asked
// about again.
func (s *Service) Get(ctx context.Context, id string) (View, error) {
	s.mu.Lock()
	r, err := s.find(id)
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	v := r.view()
	s.mu.Unlock()
	for i := range v.Executions {
		e := &v.Executions[i]
		if e.Active() {
			continue
		}
		for j, step := range e.Steps {
			if step.State != Running {
				continue
			}
			if now := s.steps.Outcome(ctx, step); now.State != Running {
				e.Steps[j] = now
				s.set(id, e.ID, func(x *Execution) { x.Steps[j] = now })
			}
		}
	}
	return v, nil
}

// Save adds a run, or changes the one with in.ID if it is still in.Version.
func (s *Service) Save(in Run) (Run, error) {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len(in.Name) > 60 || strings.ContainsFunc(in.Name, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return in, Invalid("Give the run a name of up to 60 characters.")
	case !slices.Contains([]string{Deploy, Update, Restart, Stop, Start, Backup}, in.Action):
		return in, Invalid("Choose an action.")
	case len(in.Stacks) == 0 || len(in.Stacks) > MaxStacks:
		return in, Invalid(fmt.Sprintf("Pick between 1 and %d stacks.", MaxStacks))
	case in.Schedule != nil && !in.Schedule.Valid():
		return in, Invalid("Check the time and the IANA time zone.")
	}
	for i, m := range in.Stacks {
		if slices.ContainsFunc(in.Stacks[:i], func(o Member) bool { return o.Stack == m.Stack }) {
			return in, Invalid("Pick each stack once.")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return in, errStorage
	}
	if slices.ContainsFunc(s.all, func(r *saved) bool { return r.Run.ID != in.ID && r.Run.Name == in.Name }) {
		return in, Invalid("Another run has this name.")
	}
	in.UpdatedAt = s.now().UTC()
	before := s.all
	var old Run
	var r *saved
	if in.ID == "" {
		if len(s.all) >= MaxRuns {
			return in, ErrFull
		}
		in.ID, in.Version = newID("run_"), 1
		r = &saved{Run: in}
		s.all = append(slices.Clip(s.all), r)
	} else {
		var err error
		if r, err = s.find(in.ID); err != nil {
			return in, err
		}
		if r.view().Active() {
			return in, ErrActive
		}
		if r.Run.Version != in.Version {
			return in, ErrChanged
		}
		old = r.Run
		in.Version++
		r.Run = in
	}
	if err := s.write(); err != nil {
		s.all = before
		if old.ID != "" {
			r.Run = old
		}
		return in, err
	}
	return in, nil
}

// Delete removes a run and its history. The stacks' own records stay.
func (s *Service) Delete(id string, version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return err
	}
	if r.view().Active() {
		return ErrActive
	}
	if r.Run.Version != version {
		return ErrChanged
	}
	before := s.all
	s.all = slices.DeleteFunc(slices.Clone(s.all), func(o *saved) bool { return o == r })
	if err := s.write(); err != nil {
		s.all = before
		return err
	}
	return nil
}

// add puts a new execution first. A review nobody started is dropped.
func (r *saved) add(e *Execution) {
	r.Executions = slices.DeleteFunc(r.Executions, func(o *Execution) bool { return o.State == Planned || o.State == Blocked })
	r.Executions = append([]*Execution{e}, r.Executions...)
	r.Executions = r.Executions[:min(len(r.Executions), history)]
}

func (s *Service) execution(r *saved, scheduled bool, who Person) *Execution {
	e := &Execution{ID: newID("exec_"), RunVersion: r.Run.Version, Action: r.Run.Action, Scheduled: scheduled, Person: who, At: s.now().UTC()}
	for _, m := range r.Run.Order() {
		e.Steps = append(e.Steps, Step{Stack: m.Stack, State: Pending})
	}
	return e
}

// set changes one execution and saves it, reporting whether it was saved.
func (s *Service) set(run, execution string, change func(*Execution)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(run)
	if err != nil {
		return false
	}
	for _, e := range r.Executions {
		if e.ID == execution {
			change(e)
			return s.write() == nil
		}
	}
	return false
}

// work runs f until it returns. It goes on after the request that asked for it,
// keeping what ctx says of who that was.
func (s *Service) work(ctx context.Context, f func(context.Context)) {
	ctx = context.WithoutCancel(ctx)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f(ctx)
	}()
}

// Plan plans every step of a run started by hand. It returns at once; the
// execution is Planning until every step is planned.
func (s *Service) Plan(ctx context.Context, id string, who Person) (Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	switch {
	case err != nil:
		return Execution{}, err
	case s.life.Err() != nil:
		return Execution{}, errStopping
	}
	if r.view().Active() {
		return Execution{}, ErrActive
	}
	e := s.execution(r, false, who)
	e.State = Planning
	run := r.Run
	run.Stacks = run.Order()
	r.add(e)
	if err := s.write(); err != nil {
		r.Executions = r.Executions[1:]
		return Execution{}, err
	}
	out := *e
	out.Steps = slices.Clone(e.Steps)
	s.work(ctx, func(ctx context.Context) {
		end := Planned
		for i, m := range run.Stacks {
			if s.life.Err() != nil {
				s.set(run.ID, out.ID, func(x *Execution) { interrupt(x, s.now()) })
				return
			}
			step := s.steps.Plan(ctx, who, run.Action, m)
			if step.State != Planned && !step.settled() {
				end = Blocked
			}
			s.set(run.ID, out.ID, func(x *Execution) { x.Steps[i] = step })
		}
		s.set(run.ID, out.ID, func(x *Execution) { x.State = end })
	})
	return out, nil
}

// Start sends a planned execution, step by step. Only who planned it may, so
// that a stack that needs a second person waits for one on its own page.
// allowed is asked before every step whether they still may.
func (s *Service) Start(ctx context.Context, id, execution string, who Person, allowed func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	switch {
	case err != nil:
		return err
	case s.life.Err() != nil:
		return errStopping
	case r.view().Active():
		return ErrActive
	}
	i := slices.IndexFunc(r.Executions, func(e *Execution) bool { return e.ID == execution })
	if i < 0 {
		return ErrNotFound
	}
	e := r.Executions[i]
	if e.State != Planned || e.Person.By != who.By || e.RunVersion != r.Run.Version {
		return ErrNotPlanned
	}
	e.State, e.Person, e.At = Running, who, s.now().UTC()
	if err := s.write(); err != nil {
		e.State = Planned
		return err
	}
	run, steps := r.Run, slices.Clone(e.Steps)
	run.Stacks = run.Order()
	s.work(ctx, func(ctx context.Context) {
		s.run(run, execution, func(i int, sent func(string)) Step {
			step := steps[i]
			switch {
			case step.State == UpToDate:
				return step
			case !allowed():
				step.State, step.Reason = Refused, "not_allowed"
				return step
			}
			return s.steps.Apply(ctx, who, run.Action, run.Stacks[i], step, sent)
		})
	})
	return nil
}

// run works through the steps of an execution, one after the other, and stops
// at the first that did not succeed. Nothing is sent that could not first be
// written down.
func (s *Service) run(run Run, execution string, do func(int, func(string)) Step) {
	end, reason := Done, ""
	for i := range run.Stacks {
		if s.life.Err() != nil {
			s.set(run.ID, execution, func(x *Execution) { interrupt(x, s.now()) })
			return
		}
		var before Step
		if !s.set(run.ID, execution, func(x *Execution) {
			before = x.Steps[i]
			if !x.Steps[i].settled() {
				x.Steps[i].State = Running
			}
		}) {
			end, reason = Stopped, "not_recorded"
			s.set(run.ID, execution, func(x *Execution) { x.Steps[i] = before })
			break
		}
		step := do(i, func(id string) {
			s.set(run.ID, execution, func(x *Execution) { x.Steps[i].RequestID = id })
		})
		if step.State == Running {
			if s.life.Err() != nil {
				s.set(run.ID, execution, func(x *Execution) { x.Steps[i] = step; interrupt(x, s.now()) })
				return
			}
			// No final answer: whether it happened is not known.
			step.State = Unknown
		}
		s.set(run.ID, execution, func(x *Execution) { x.Steps[i] = step })
		if !step.settled() {
			end = Stopped
			break
		}
	}
	s.set(run.ID, execution, func(x *Execution) {
		x.State, x.Reason, x.Ended = end, reason, s.now().UTC()
		for i := range x.Steps {
			if st := x.Steps[i].State; st == Pending || st == Planned {
				x.Steps[i].State = NotRun
			}
		}
	})
}

// Schedule starts the scheduled runs as their times come, until ctx ends. It
// looks once a minute at what it holds in memory and asks no host.
func (s *Service) Schedule(ctx context.Context) {
	defer s.Stop()
	if !s.steps.CanSchedule() {
		<-ctx.Done()
		return
	}
	for {
		s.due(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(s.now().Truncate(time.Minute).Add(time.Minute))):
		}
	}
}

// due starts or records each run whose daily time has come, by the rules of a
// stack's schedule: up to an hour late, once a local day, never for a time
// before it was saved.
func (s *Service) due(ctx context.Context) {
	now := s.now()
	type missed struct {
		run    Run
		reason string
	}
	var skipped []missed
	s.mu.Lock()
	for _, r := range s.all {
		if r.Run.Schedule == nil {
			continue
		}
		slot, clock, err := r.Run.Schedule.Latest(now)
		key := slot.Format("2006-01-02")
		if err != nil || !r.Run.UpdatedAt.Before(slot) || r.Slot >= key {
			continue
		}
		e := s.execution(r, true, Person{})
		switch {
		case clock:
			e.Reason = "schedule_clock_skipped"
		case now.Sub(slot) > webhooks.LateLimit:
			e.Reason = "schedule_missed"
		case r.view().Active():
			e.Reason = "schedule_busy"
		}
		if e.Reason == "" {
			e.State = Running
		} else {
			e.State, e.Ended = Skipped, now.UTC()
			for i := range e.Steps {
				e.Steps[i].State = NotRun
			}
		}
		was := r.Slot
		r.Slot = key
		// A review a person is reading stays.
		r.Executions = append([]*Execution{e}, r.Executions...)
		r.Executions = r.Executions[:min(len(r.Executions), history)]
		if s.write() != nil {
			r.Slot, r.Executions = was, r.Executions[1:]
			continue
		}
		run := r.Run
		run.Stacks = run.Order()
		if e.State == Skipped {
			skipped = append(skipped, missed{run, e.Reason})
			continue
		}
		id := e.ID
		s.work(ctx, func(context.Context) {
			s.run(run, id, func(i int, sent func(string)) Step {
				return s.steps.Schedule(s.life, run, run.Stacks[i], sent)
			})
		})
	}
	s.mu.Unlock()
	for _, m := range skipped {
		s.steps.Missed(ctx, m.run, m.reason)
	}
}

func newID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("secure randomness unavailable")
	}
	return prefix + hex.EncodeToString(b)
}
