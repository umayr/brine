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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/ownerfile"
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

// State is where an execution or one of its steps is.
type State string

// The states of an execution.
const (
	Planning    State = "planning"
	Planned     State = "planned" // every step is planned and none was sent
	Blocked     State = "blocked" // a step could not be planned, so none can be sent
	Running     State = "running"
	Done        State = "done"
	Stopped     State = "stopped"
	Interrupted State = "interrupted" // Brine stopped in the middle
	// Skipped is a scheduled time that passed without a run, and a step of an
	// update that leaves its stack stopped.
	Skipped State = "skipped"
)

// The states of a step, besides Planned and Running.
const (
	Pending   State = "pending"
	UpToDate  State = "up_to_date" // nothing newer, so nothing is sent
	Succeeded State = "succeeded"
	Failed    State = "failed"
	Refused   State = "refused"
	Waiting   State = "waiting" // for a second person
	Unknown   State = "unknown"
	NotRun    State = "not_run"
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
	State State  `json:"state"`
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
	State      State     `json:"state"`
	Reason     string    `json:"reason,omitempty"`
	Steps      []Step    `json:"steps"`
}

// As is the step in another state, with the fixed word for why.
func (s Step) As(state State, reason string) Step {
	s.State, s.Reason = state, reason
	return s
}

// settled is a step that lets the run go on.
func (s Step) settled() bool {
	return s.State == Succeeded || s.State == UpToDate || s.State == Skipped
}

// Active reports whether Brine is working on it.
func (e Execution) Active() bool { return e.State == Planning || e.State == Running }

func (e *Execution) clone() Execution {
	out := *e
	out.Steps = slices.Clone(e.Steps)
	return out
}

// end closes an execution. What was not sent is not run; a step in flight stays
// Running until its request says how it ended.
func (e *Execution) end(state State, reason string, now time.Time) {
	e.State, e.Reason, e.Ended = state, reason, now.UTC()
	for i, st := range e.Steps {
		if st.State == Pending || st.State == Planned || (st.State == Running && st.RequestID == "") {
			e.Steps[i].State = NotRun
		}
	}
}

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
				e.end(Interrupted, "", s.now())
			}
		}
	}
	return s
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
	if err != nil || ownerfile.Replace(s.path, data) != nil {
		return errStorage
	}
	return nil
}

// keep saves all as the runs there are, or leaves them as they were. Callers
// hold s.mu.
func (s *Service) keep(all []*saved) error {
	was := s.all
	s.all = all
	err := s.write()
	if err != nil {
		s.all = was
	}
	return err
}

// change is keep with next in the place of r.
func (s *Service) change(r *saved, next saved) error {
	all := slices.Clone(s.all)
	all[slices.Index(all, r)] = &next
	return s.keep(all)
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

// idle is the run if it is not being planned or run.
func (s *Service) idle(id string) (*saved, error) {
	r, err := s.find(id)
	if err == nil && slices.ContainsFunc(r.Executions, func(e *Execution) bool { return e.Active() }) {
		return nil, ErrActive
	}
	return r, err
}

// View is a run with its executions, newest first.
type View struct {
	Run
	Executions []Execution `json:"executions"`
}

func (r *saved) view() View {
	v := View{Run: r.Run, Executions: make([]Execution, len(r.Executions))}
	for i, e := range r.Executions {
		v.Executions[i] = e.clone()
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
	if in.ID == "" {
		if len(s.all) >= MaxRuns {
			return in, ErrFull
		}
		in.ID, in.Version = newID("run_"), 1
		return in, s.keep(append(slices.Clip(s.all), &saved{Run: in}))
	}
	r, err := s.idle(in.ID)
	if err != nil {
		return in, err
	}
	if r.Run.Version != in.Version {
		return in, ErrChanged
	}
	in.Version++
	next := *r
	next.Run = in
	return in, s.change(r, next)
}

// Delete removes a run and its history. The stacks' own records stay.
func (s *Service) Delete(id string, version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idle(id)
	if err != nil {
		return err
	}
	if r.Run.Version != version {
		return ErrChanged
	}
	return s.keep(slices.DeleteFunc(slices.Clone(s.all), func(o *saved) bool { return o == r }))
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

// begin puts a new execution first.
func (r *saved) begin(state State, now time.Time) *Execution {
	e := &Execution{ID: newID("exec_"), RunVersion: r.Run.Version, Action: r.Run.Action, State: state, At: now.UTC()}
	for _, m := range r.Run.Order() {
		e.Steps = append(e.Steps, Step{Stack: m.Stack, State: Pending})
	}
	r.Executions = append([]*Execution{e}, r.Executions...)
	r.Executions = r.Executions[:min(len(r.Executions), history)]
	return e
}

// Plan plans every step of a run started by hand. It returns at once; the
// execution is Planning until every step is planned.
func (s *Service) Plan(ctx context.Context, id string, who Person) (Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return Execution{}, errStopping
	}
	r, err := s.idle(id)
	if err != nil {
		return Execution{}, err
	}
	next := *r
	// A review nobody started is dropped.
	next.Executions = slices.DeleteFunc(slices.Clone(r.Executions), func(o *Execution) bool { return o.State == Planned || o.State == Blocked })
	e := next.begin(Planning, s.now())
	e.Person = who
	if err := s.change(r, next); err != nil {
		return Execution{}, err
	}
	w := worker{s, r.Run, e.clone()}
	s.wg.Go(func() { w.plan(context.WithoutCancel(ctx)) })
	return e.clone(), nil
}

// Start sends a planned execution, step by step. Only who planned it may, so
// that a stack that needs a second person waits for one on its own page.
// allowed is asked before every step whether they still may.
func (s *Service) Start(ctx context.Context, id, execution string, who Person, allowed func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return errStopping
	}
	r, err := s.idle(id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(r.Executions, func(e *Execution) bool { return e.ID == execution })
	if i < 0 {
		return ErrNotFound
	}
	e := r.Executions[i]
	if e.State != Planned || e.Person.By != who.By || e.RunVersion != r.Run.Version {
		return ErrNotPlanned
	}
	was := *e
	e.State, e.Person, e.At = Running, who, s.now().UTC()
	if err := s.write(); err != nil {
		*e = was
		return err
	}
	ctx = context.WithoutCancel(ctx)
	w := worker{s, r.Run, e.clone()}
	s.wg.Go(func() {
		w.send(func(m Member, step Step, sent func(string)) Step {
			switch {
			case step.State == UpToDate:
				return step
			case !allowed():
				return step.As(Refused, "not_allowed")
			}
			return s.steps.Apply(ctx, who, w.run.Action, m, step, sent)
		})
	})
	return nil
}

// worker goes through one execution of a run in the background, after the
// request that asked for it has its answer.
type worker struct {
	*Service
	run Run
	// was is the execution when the work began.
	was Execution
}

// put writes one step down, reporting whether it was saved.
func (w worker) put(i int, step Step) bool {
	return w.set(w.run.ID, w.was.ID, func(e *Execution) { e.Steps[i] = step })
}

func (w worker) end(state State, reason string) {
	w.set(w.run.ID, w.was.ID, func(e *Execution) { e.end(state, reason, w.now()) })
}

// plan plans every step, also after one that is refused.
func (w worker) plan(ctx context.Context) {
	end := Planned
	for i, m := range w.run.Order() {
		if w.life.Err() != nil {
			w.end(Interrupted, "")
			return
		}
		step := w.steps.Plan(ctx, w.was.Person, w.run.Action, m)
		if step.State != Planned && !step.settled() {
			end = Blocked
		}
		w.put(i, step)
	}
	w.set(w.run.ID, w.was.ID, func(e *Execution) { e.State = end })
}

// send does the steps one after the other and stops at the first that did not
// succeed. Nothing is sent that could not first be written down.
func (w worker) send(do func(m Member, step Step, sent func(string)) Step) {
	for i, m := range w.run.Order() {
		if w.life.Err() != nil {
			w.end(Interrupted, "")
			return
		}
		step := w.was.Steps[i]
		sending := step
		if !step.settled() {
			sending.State = Running
		}
		if !w.put(i, sending) {
			w.put(i, step)
			w.end(Stopped, "not_recorded")
			return
		}
		step = do(m, step, func(id string) {
			sending.RequestID = id
			w.put(i, sending)
		})
		end := Stopped
		if step.State == Running {
			if w.life.Err() != nil {
				end = Interrupted
			} else {
				step.State = Unknown // whether it happened is not known
			}
		}
		w.put(i, step)
		if !step.settled() {
			w.end(end, "")
			return
		}
	}
	w.end(Done, "")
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
	var missed []func()
	s.mu.Lock()
	for _, r := range s.all {
		if r.Run.Schedule == nil {
			continue
		}
		slot, err := r.Run.Schedule.Latest(now)
		key := slot.Format("2006-01-02")
		if err != nil || !r.Run.UpdatedAt.Before(slot) || r.Slot >= key {
			continue
		}
		reason := ""
		if now.Sub(slot) > webhooks.LateLimit {
			reason = "schedule_missed"
		} else if _, err := s.idle(r.Run.ID); err != nil {
			reason = "schedule_busy"
		}
		// A review a person is reading stays.
		next := *r
		next.Slot = key
		e := next.begin(Running, now)
		e.Scheduled = true
		if reason != "" {
			e.end(Skipped, reason, now)
		}
		if s.change(r, next) != nil {
			continue
		}
		w := worker{s, r.Run, e.clone()}
		if reason != "" {
			missed = append(missed, func() { s.steps.Missed(ctx, w.run, reason) })
			continue
		}
		s.wg.Go(func() {
			w.send(func(m Member, _ Step, sent func(string)) Step { return s.steps.Schedule(s.life, w.run, m, sent) })
		})
	}
	s.mu.Unlock()
	for _, tell := range missed {
		tell()
	}
}

func newID(prefix string) string {
	b := make([]byte, 16)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}
