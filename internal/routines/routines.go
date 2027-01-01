package routines

import (
	"cmp"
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
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
)

var (
	ErrNotFound = errors.New("there is no such routine")
	ErrNoRun    = errors.New("there is no such run")
	ErrActive   = errors.New("the routine is planning or running, or waits for an answer")
	ErrChanged  = errors.New("the routine changed since this was shown")
	ErrFull     = fmt.Errorf("Brine keeps at most %d routines", MaxRoutines)
	// ErrNotPlanned is a run that cannot be started: it is not a fresh review
	// of the routine by this person.
	ErrNotPlanned     = errors.New("this plan cannot be started; plan the routine again")
	ErrNotContinuable = errors.New("there is nothing of this run to continue")
	ErrNotRunning     = errors.New("this run is not running")
	// ErrNotAsked is an answer to a question that has been answered, or that the
	// run never asked.
	ErrNotAsked     = errors.New("the run no longer asks this")
	ErrStillUnknown = errors.New("what became of it is still not known, so it cannot be tried again")
	ErrStillRunning = errors.New("it is still running; answer once it has ended")
	errStorage      = errors.New("the saved routines cannot be read or written")
	errStopping     = errors.New("Brine is stopping")
)

// Invalid is why a routine cannot be saved, in a sentence.
type Invalid string

func (e Invalid) Error() string { return string(e) }

type saved struct {
	Routine Routine `json:"routine"`
	// Slot is the local date of the newest scheduled time dealt with.
	Slot string `json:"slot,omitempty"`
	// Runs are newest first.
	Runs []*Run `json:"runs,omitempty"`
	// Stopped is what Stop all stopped of a host and has not been brought back,
	// and StoppedAt when it was last pressed.
	Stopped   []Target  `json:"stopped,omitempty"`
	StoppedAt time.Time `json:"stopped_at,omitzero"`
}

// Service keeps the routines in one private file and works through their runs.
type Service struct {
	path string
	does Does
	now  func() time.Time

	mu sync.Mutex
	// all is nil when the file could not be read; nothing is then run or saved.
	all    []*saved
	broken bool
	// file gives the routines of the settings file, as the stacks are now, and
	// filed is what it gave last.
	file  func() []Routine
	filed []Routine

	// left are the runs that were running when Brine stopped, for Resume.
	left []string
	// unsaved is a change of a run that could not be written, retrying whether
	// that is being tried again, and pause how long until the first time.
	unsaved, retrying bool
	pause             time.Duration

	// life ends when Brine stops: nothing more is sent after that.
	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

// Open reads the routines kept at path. A run that an earlier Brine was planning
// is interrupted; one that was running goes on with Resume, and one that asks
// still does. A file that cannot be read is reported by every call, never taken
// for no routines.
func Open(path string, does Does) *Service {
	s := &Service{path: path, does: does, now: time.Now, pause: time.Second}
	s.life, s.stop = context.WithCancel(context.Background())
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil, json.Unmarshal(data, &s.all) != nil:
		s.all, s.broken = nil, true
		return s
	}
	for _, r := range s.all {
		for _, run := range r.Runs {
			switch run.State {
			case Planning:
				run.end(Interrupted, "", s.now())
			case Running:
				s.left = append(s.left, run.ID)
			}
		}
	}
	return s
}

// Fix has the routines of the settings file beside the saved ones, each in the
// place of a saved one of its name. file is asked again at each use, as the
// stacks it names come and go; it gives each routine an ID and a Version that
// changes with what it says.
func (s *Service) Fix(file func() []Routine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.file = file
}

// Stop starts nothing further. What is in flight is left to Brine's drain. What
// could not be written is tried once more.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	if s.unsaved {
		_ = s.write()
	}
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
	s.unsaved = false
	return nil
}

// rewrite writes what could not be written until it is, so that a restart does
// not go on with a run that has ended. Callers hold s.mu.
func (s *Service) rewrite() {
	s.unsaved = true
	if s.retrying {
		return
	}
	s.retrying = true
	go func() {
		for pause := s.pause; ; pause = min(2*pause, time.Minute) {
			select {
			case <-s.life.Done():
				return // Stop writes
			case <-time.After(pause):
			}
			s.mu.Lock()
			if s.unsaved && s.life.Err() == nil {
				_ = s.write()
			}
			again := s.unsaved
			s.retrying = again
			s.mu.Unlock()
			if !again {
				return
			}
		}
	}()
}

// keep saves all as the routines there are, or leaves them as they were.
// Callers hold s.mu.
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

// sync brings the settings file's routines up to what the file and the stacks
// say now. One that is being worked on is left until that has ended. Callers
// hold s.mu.
func (s *Service) sync() error {
	if s.broken {
		return errStorage
	}
	s.filed = nil
	if s.file != nil {
		s.filed = s.file()
	}
	changed := false
	all := slices.DeleteFunc(slices.Clone(s.all), func(r *saved) bool {
		gone := r.Routine.FromFile && !r.active() && !slices.ContainsFunc(s.filed, func(f Routine) bool { return f.ID == r.Routine.ID })
		changed = changed || gone
		return gone
	})
	for _, f := range s.filed {
		f.FromFile, f.UpdatedAt = true, s.now().UTC()
		i := slices.IndexFunc(all, func(r *saved) bool { return r.Routine.ID == f.ID })
		switch {
		case i < 0:
			all = append(all, &saved{Routine: f})
		case all[i].Routine.Version != f.Version && !all[i].active():
			next := *all[i]
			next.Routine = f
			all[i] = &next
		default:
			continue
		}
		changed = true
	}
	if !changed {
		return nil
	}
	return s.keep(all)
}

func (r *saved) active() bool {
	return slices.ContainsFunc(r.Runs, func(run *Run) bool { return run.Active() })
}

// hidden is a saved routine whose name the settings file has. Callers hold s.mu.
func (s *Service) hidden(r *saved) bool {
	return !r.Routine.FromFile && s.named(r.Routine.Name)
}

// abandoned is a routine of the settings file that the file no longer has, or
// has with other steps, so that no run of it goes on or takes an answer. Callers
// hold s.mu, after sync.
func (s *Service) abandoned(r *saved) bool {
	return r.Routine.FromFile && !slices.ContainsFunc(s.filed, func(f Routine) bool { return f.ID == r.Routine.ID && f.Written == r.Routine.Written })
}

// named reports whether the settings file has a routine of the name.
func (s *Service) named(name string) bool {
	return slices.ContainsFunc(s.all, func(r *saved) bool { return r.Routine.FromFile && r.Routine.Name == name })
}

// find is the routine of the ID, never that of a host's maintenance. Callers
// hold s.mu.
func (s *Service) find(id string) (*saved, error) {
	if err := s.sync(); err != nil {
		return nil, err
	}
	r, err := s.lookup(id)
	if err == nil && r.Routine.Host != "" {
		return nil, ErrNotFound
	}
	return r, err
}

// lookup is find without reading the settings file again.
func (s *Service) lookup(id string) (*saved, error) {
	if s.broken {
		return nil, errStorage
	}
	for _, r := range s.all {
		if r.Routine.ID == id && !s.hidden(r) {
			return r, nil
		}
	}
	return nil, ErrNotFound
}

// idle is the routine if it is not being planned or run.
func (s *Service) idle(id string) (*saved, error) {
	r, err := s.find(id)
	if err == nil && r.active() {
		return nil, ErrActive
	}
	return r, err
}

func (r *saved) view() View {
	v := View{Routine: r.Routine, Runs: make([]Run, len(r.Runs))}
	for i, run := range r.Runs {
		v.Runs[i] = run.clone()
	}
	return v
}

// Active reports whether a run of the routine is being planned or run.
func (v View) Active() bool { return slices.ContainsFunc(v.Runs, Run.Active) }

// List is every routine, by name.
func (s *Service) List() ([]View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(); err != nil {
		return nil, err
	}
	out := []View{}
	for _, r := range s.all {
		if !s.hidden(r) && r.Routine.Host == "" {
			out = append(out, r.view())
		}
	}
	slices.SortFunc(out, func(a, b View) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// IDs are those of the routines there are: the saved ones, also a hidden one,
// and the settings file's.
func (s *Service) IDs() (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range s.all {
		// One of the file that it has no longer is only still at work.
		if !r.Routine.FromFile {
			out[r.Routine.ID] = true
		}
	}
	for _, f := range s.filed {
		out[f.ID] = true
	}
	return out, nil
}

// Get is one routine. An item that was in flight when its run ended, or waited
// for a second person, is asked about again.
func (s *Service) Get(ctx context.Context, id string) (View, error) {
	s.mu.Lock()
	r, err := s.find(id)
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	v := r.view()
	s.mu.Unlock()
	for i := range v.Runs {
		if run := &v.Runs[i]; !run.Active() {
			s.ask(ctx, id, run, Running, Waiting)
		}
	}
	return v, nil
}

// ask asks what became of the items of an ended run that are in one of states,
// and keeps the answers.
func (s *Service) ask(ctx context.Context, id string, run *Run, states ...State) {
	for i, it := range run.Items {
		if !slices.Contains(states, it.State) {
			continue
		}
		now := s.does.Outcome(ctx, it)
		if now.State == Running || now.State == it.State {
			continue
		}
		run.Items[i] = now
		s.set(id, run.ID, func(x *Run) { x.Items[i] = now })
	}
}

// Check refuses a routine that cannot be saved, whatever its stacks are. It
// fills in what a step left out.
func Check(in *Routine) error {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len(in.Name) > 60 || strings.ContainsFunc(in.Name, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return Invalid("Give the routine a name of up to 60 characters.")
	case len(in.Steps) == 0 || len(in.Steps) > MaxSteps:
		return Invalid(fmt.Sprintf("Add between 1 and %d steps.", MaxSteps))
	case in.Schedule != nil && !in.Schedule.Valid():
		return Invalid("Check the time, the day and the IANA time zone.")
	}
	in.Steps = slices.Clone(in.Steps)
	total, deployed := 0, map[store.StackID]bool{}
	for i := range in.Steps {
		step := &in.Steps[i]
		step.OnFailure = cmp.Or(step.OnFailure, StopHere)
		total += len(step.On)
		switch {
		case !slices.Contains(Actions, step.Action):
			return Invalid("Choose an action.")
		case step.OnFailure != StopHere && step.OnFailure != GoOn && step.OnFailure != Ask:
			return Invalid("Choose what follows a failure.")
		case len(step.On) == 0:
			return Invalid("Pick a stack for each step.")
		case total > MaxTargets:
			return Invalid(fmt.Sprintf("A routine names at most %d stacks over its steps.", MaxTargets))
		}
		for j, m := range step.On {
			switch {
			case (m.Job != "") != (step.Action == Job):
				return Invalid("A job step names a job of each stack, and no other step does.")
			case slices.ContainsFunc(step.On[:j], func(o Target) bool { return o.Stack == m.Stack && o.Job == m.Job }):
				return Invalid("Pick each stack once in a step.")
			}
			if step.Action != Deploy && step.Action != Update {
				continue
			}
			if deployed[m.Stack] {
				return Invalid("Deploy or update a stack only once in a routine.")
			}
			deployed[m.Stack] = true
		}
	}
	return nil
}

// Save adds a routine, or changes the one with in.ID if it is still in.Version.
func (s *Service) Save(in Routine) (Routine, error) {
	if err := Check(&in); err != nil {
		return in, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(); err != nil {
		return in, err
	}
	var was *saved
	if in.ID != "" {
		r, err := s.idle(in.ID)
		if err != nil {
			return in, err
		}
		was = r
	}
	switch {
	case was != nil && was.Routine.FromFile || s.named(in.Name):
		return in, settingsfile.ErrSet
	case slices.ContainsFunc(s.all, func(r *saved) bool { return r != was && r.Routine.Name == in.Name }):
		return in, Invalid("Another routine has this name.")
	}
	in.UpdatedAt, in.FromFile = s.now().UTC(), false
	if was == nil {
		own := 0
		for _, r := range s.all {
			if !r.Routine.FromFile && r.Routine.Host == "" {
				own++
			}
		}
		if own >= MaxRoutines {
			return in, ErrFull
		}
		in.ID, in.Version = newID("rtn_"), 1
		return in, s.keep(append(slices.Clip(s.all), &saved{Routine: in}))
	}
	if was.Routine.Version != in.Version {
		return in, ErrChanged
	}
	in.Version++
	next := *was
	next.Routine = in
	return in, s.change(was, next)
}

// Delete removes a routine and its runs. The stacks' own records stay.
func (s *Service) Delete(id string, version int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idle(id)
	switch {
	case err != nil:
		return err
	case r.Routine.FromFile:
		return settingsfile.ErrSet
	case r.Routine.Version != version:
		return ErrChanged
	}
	return s.keep(slices.DeleteFunc(slices.Clone(s.all), func(o *saved) bool { return o == r }))
}

// kept is the routine of the ID, also a hidden one, or nil. Callers hold s.mu.
func (s *Service) kept(id string) *saved {
	if i := slices.IndexFunc(s.all, func(r *saved) bool { return r.Routine.ID == id }); i >= 0 {
		return s.all[i]
	}
	return nil
}

// set changes one run and saves it, reporting whether it was saved. What became
// of a run is written down also where its routine is hidden by now, and later
// where it cannot be written now.
func (s *Service) set(id, run string, change func(*Run)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.kept(id)
	if r == nil {
		return false
	}
	found := r.run(run)
	if found == nil {
		return false
	}
	change(found)
	if r.Routine.Host != "" {
		r.settle(found)
	}
	if s.write() != nil {
		s.rewrite()
		return false
	}
	return true
}

func (r *saved) run(id string) *Run {
	for _, run := range r.Runs {
		if run.ID == id {
			return run
		}
	}
	return nil
}

func newID(prefix string) string {
	b := make([]byte, 16)
	rand.Read(b)
	return prefix + hex.EncodeToString(b)
}
