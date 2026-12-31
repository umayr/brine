// Package moves leads the move of a stack to another host with its data, see
// "Moving a stack" in agent.proto. Brine keeps one record for each stack, saved
// before every step, and each host keeps a mark of its own. What a step finds is
// always asked of the hosts, so that going on after a restart, a lost link or a
// lost answer is the same as going on. Whatever they do not settle waits for a
// person. While a move has not ended, the record holds the stack against every
// other request.
package moves

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// State is where a move is. The first three hold the stack.
type State string

const (
	Moving     State = "moving"
	Cancelling State = "cancelling"
	Returning  State = "returning" // to the old copy
	Done       State = "done"
	Cancelled  State = "cancelled"
	Refused    State = "refused" // before anything was changed
	Returned   State = "returned"
)

// Step is what is next of a move that is moving or returning.
type Step string

// The steps of a move, in order, and those of returning to the old copy.
const (
	Survey Step = "survey"
	Check  Step = "check"
	Down   Step = "down"
	Mark   Step = "mark"
	Copy   Step = "copy"
	Switch Step = "switch" // from here on it cannot be cancelled
	Finish Step = "finish"

	BackDown   Step = "back_down"
	BackMark   Step = "back_mark"
	BackSwitch Step = "back_switch"
	BackOpen   Step = "back_open"
	BackUndo   Step = "back_undo" // a return that was cancelled

	// What a cancel does is told as these two. The record keeps the step at which
	// it came.
	Unlock  Step = "cancel"
	CleanUp Step = "clean_up"
)

// Steps are those of a move, in order.
var Steps = []Step{Survey, Check, Down, Mark, Copy, Switch, Finish}

func reached(m Move, step Step) bool {
	return slices.Index(Steps, m.Step) >= slices.Index(Steps, step)
}

var (
	ErrNotFound   = errors.New("the stack has no such move")
	ErrActive     = errors.New("the stack is already being moved")
	ErrTooLate    = errors.New("the stack's target has changed, so the move can no longer be cancelled")
	ErrNotReview  = errors.New("this review is no longer the newest, or it is too old; review the move again")
	ErrRefused    = errors.New("the move is refused, for the reasons the review names")
	ErrConfirm    = errors.New("the stack's exact name must be typed to confirm this")
	ErrNotWaiting = errors.New("the move does not wait for anybody")
	ErrNoReturn   = errors.New("there is no old copy to return to from here")
	ErrLeft       = errors.New("the copies of the stack's cancelled move are not deleted yet")
	ErrNoMark     = errors.New("no unfinished move is on record on that host")
	errStorage    = errors.New("the record of the move cannot be saved")
	errChanged    = errors.New("the move went on meanwhile")
	errStopping   = errors.New("Brine is stopping")
)

// Host is one of the two hosts, by its deploy ID.
type Host struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Person is who started the move: By is auth.Who's name, and Name and Via are what
// the audit log records.
type Person struct{ By, Name, Via string }

// Reason is why a move is refused or waits, or with Warning what to know. Detail
// is a host's own words or Brine's.
type Reason struct {
	Code    string `json:"code"`
	Warning bool   `json:"warning,omitempty"`
	Host    string `json:"host,omitempty"` // the name of the host it is of
	Kind    string `json:"kind,omitempty"`
	Name    string `json:"name,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Remedy  string `json:"remedy,omitempty"`
}

func (r *Reason) Error() string { return cmp.Or(r.Detail, r.Code) }

// SinceError is why a move does not begin although its review refused nothing:
// the review's page does not name it.
type SinceError struct{ Why Reason }

func (e *SinceError) Error() string {
	why := e.Why.Error()
	if e.Why.Host != "" {
		why = "on " + e.Why.Host + ", " + why
	}
	if e.Why.Remedy != "" {
		why += "; " + e.Why.Remedy
	}
	return "nothing was moved: " + why
}

// Item is one volume or folder and how far its copy is: "", or the state the
// new host gave.
type Item struct {
	Kind  string  `json:"kind"`
	Name  string  `json:"name"`
	Size  *uint64 `json:"size_bytes,omitempty"`
	Files *uint64 `json:"files,omitempty"`
	State string  `json:"state,omitempty"`
	// Tries is how often its copy was begun since somebody last said to go on.
	Tries int `json:"tries,omitempty"`
}

func (i Item) key() string { return i.Kind + " " + i.Name }

// Move is the record of a stack's last move.
type Move struct {
	ID string `json:"id"` // the hosts' move_id
	// Stack is the stack's ID and Name what the hosts know it by. Identity
	// tells it from another of the same ID.
	Stack    store.StackID `json:"stack"`
	Name     string        `json:"name,omitempty"`
	Identity string        `json:"stack_id"`
	From     Host          `json:"from"`
	To       Host          `json:"to"`
	By       Person        `json:"by"`
	Started  time.Time     `json:"started"`
	// Turn is when it, or the return, asked for its hosts: the first goes first.
	Turn  time.Time `json:"turn"`
	Ended time.Time `json:"ended,omitzero"`
	State State     `json:"state"`
	Step  Step      `json:"step"`
	// Why is what a person has to settle before it goes on, or why it was
	// refused.
	Why *Reason `json:"why,omitempty"`
	// Request is the down's.
	Request string          `json:"request,omitempty"`
	Items   []Item          `json:"items,omitempty"`
	Survey  json.RawMessage `json:"survey,omitempty"`
	// DownAt is when the app was down.
	DownAt time.Time `json:"down_at,omitzero"`
	// Finished says that the new host may start the stack, or could at one time.
	Finished bool `json:"finished,omitempty"`
	// Unasked lets a cancel go on though the new host could not be asked.
	Unasked bool `json:"unasked,omitempty"`
	// Left says that the new host still has what a cancelled move wrote.
	Left bool `json:"left,omitempty"`
	// BackID is the move_id of the mark a return leaves on the new host.
	BackID string `json:"back_id,omitempty"`
}

// Active reports whether the move holds the stack.
func (m Move) Active() bool {
	return m.State == Moving || m.State == Cancelling || m.State == Returning
}

// works reports whether Brine has something to do for it now.
func (m Move) works() bool { return (m.Active() || m.Left) && m.Why == nil }

// Waits reports whether it waits for a person.
func (m Move) Waits() bool { return (m.Active() || m.Left) && m.Why != nil }

// Cancellable reports whether Cancel is still possible.
func (m Move) Cancellable() bool {
	return m.State == Moving && !reached(m, Switch) || m.State == Returning && m.Finished && (m.Step == BackDown || m.Step == BackMark)
}

// Returnable reports whether the old copy can be returned to.
func (m Move) Returnable() bool {
	return m.State == Done || m.State == Moving && m.Step == Finish && m.Why != nil
}

// OldEngine is what the old host's engine is called, and its command.
func (m Move) OldEngine() string {
	if survey, err := m.surveyed(); err == nil && survey.GetHost().GetEngine() == agentapi.EngineKind_ENGINE_KIND_PODMAN {
		return "podman"
	}
	return "docker"
}

func (m Move) clone() Move {
	m.Items = slices.Clone(m.Items)
	return m
}

// surveyed is what the old host said would be copied.
func (m Move) surveyed() (*agentapi.MoveSurvey, error) {
	var survey agentapi.MoveSurvey
	if err := protojson.Unmarshal(m.Survey, &survey); err != nil {
		return nil, &Reason{Code: "record_unreadable", Detail: "the record of what is to be copied cannot be read"}
	}
	return &survey, nil
}

// Live is what only this process knows of a move that works.
type Live struct {
	// Trouble is why the step is tried again by itself.
	Trouble string `json:"trouble,omitempty"`
	// Behind is the stack whose move has to end first.
	Behind string `json:"waits_for,omitempty"`
	// Item is what is measured, copied or read back, and Bytes how much of it.
	Item    string `json:"item,omitempty"`
	Reading bool   `json:"reading_back,omitempty"`
	Bytes   uint64 `json:"bytes,omitempty"`
	// Remaining is unset until there is enough to measure by.
	Remaining time.Duration `json:"-"`

	since time.Time // of the copy that goes on without a break
	moved uint64    // since then, both ways
}

// View is a move as it is now.
type View struct {
	Move
	Live
}

// Work is what the service asks of Brine. Hosts are named by deploy ID.
type Work interface {
	Client(host string) (agentapi.HostServiceClient, error)
	// Against is what in Brine stands against the move. asked says whether the
	// hosts can be asked too.
	Against(ctx context.Context, m Move) (reasons []Reason, asked bool)
	// Claim runs take while no other stack has the name of m on host, one of
	// its two, and lets none get it meanwhile.
	Claim(m Move, host string, take func() error) error
	Survey(ctx context.Context, m Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error)
	Check(ctx context.Context, m Move, survey *agentapi.MoveSurvey) (*agentapi.MoveTarget, error)
	// Down sends an ordinary down of the stack to host. planned is given its
	// request ID before it is sent, and nothing is sent if it fails.
	Down(ctx context.Context, m Move, host string, planned func(request string) error) error
	// Record reads a request, and Settled follows one until nothing more will be
	// learned of it.
	Record(stack store.StackID, request string) (*hostdeploy.Record, error)
	Settled(ctx context.Context, stack store.StackID, request string) (*hostdeploy.Record, error)
	Target(stack store.StackID) (string, error)
	SetTarget(ctx context.Context, m Move, host string) error
	// Hold keeps requests of the stack from starting. A move that holds the stack
	// already does not stand in its way.
	Hold(ctx context.Context, stack store.StackID) (func(), error)
	// Tell records how a step ended: why is nil for a success.
	Tell(m Move, step Step, why *Reason)
}

// Service keeps the moves, one private file for each stack, and works on them.
type Service struct {
	dir  string
	work Work
	now  func() time.Time
	save func(path string, data []byte) error
	held atomic.Pointer[[]heldName] // what Holds reads

	mu sync.Mutex
	// all is by stack. unread are the stacks whose file cannot be read, and
	// broken says that the folder cannot.
	all     map[store.StackID]*Move
	unread  map[store.StackID]bool
	broken  bool
	live    map[store.StackID]*Live
	reviews map[store.StackID]*Review
	// working has the function that interrupts the step of each worker.
	working map[store.StackID]context.CancelFunc
	changed chan struct{} // closed and replaced at every change

	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

// Open reads the moves kept in dir. Nothing is worked on before Run.
func Open(dir string, work Work) *Service {
	s := &Service{dir: dir, work: work, now: time.Now, save: ownerfile.Replace, all: map[store.StackID]*Move{}, unread: map[store.StackID]bool{},
		live: map[store.StackID]*Live{}, reviews: map[store.StackID]*Review{}, working: map[store.StackID]context.CancelFunc{}, changed: make(chan struct{})}
	s.life, s.stop = context.WithCancel(context.Background())
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.broken = !errors.Is(err, os.ErrNotExist)
		return s
	}
	defer s.publish()
	for _, e := range entries {
		stack, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		var m Move
		if err != nil || json.Unmarshal(data, &m) != nil || string(m.Stack) != stack || m.ID == "" || m.State == "" {
			s.unread[store.StackID(stack)] = true
			continue
		}
		// A move saved before stacks had IDs has no name: the ID is it.
		m.Name = cmp.Or(m.Name, stack)
		s.all[m.Stack] = &m
	}
	return s
}

// Run goes on with every move that has not ended, until ctx ends. It returns
// when nothing is worked on any more.
func (s *Service) Run(ctx context.Context) {
	s.mu.Lock()
	for stack := range s.all {
		s.start(stack)
	}
	s.mu.Unlock()
	<-ctx.Done()
	s.Stop()
}

// Stop ends the work, which goes on after the next start.
func (s *Service) Stop() {
	s.mu.Lock()
	s.stop()
	s.mu.Unlock()
	s.wg.Wait()
}

// Held refuses a stack that is being moved, or of which that is not known.
func (s *Service) Held(stack store.StackID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch m := s.all[stack]; {
	case s.broken || s.unread[stack]:
		return hostdeploy.ErrMoveUnread
	case m != nil && m.Active():
		return hostdeploy.ErrStackMoving
	}
	return nil
}

// Get is the stack's last move. It is ErrNotFound for a stack without one, and
// for one of a deleted stack of the name that has ended.
func (s *Service) Get(stack store.StackID, identity string) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken || s.unread[stack] {
		return View{}, hostdeploy.ErrMoveUnread
	}
	m := s.all[stack]
	if m == nil || m.Identity != identity && !m.Active() && !m.Left {
		return View{}, ErrNotFound
	}
	return s.view(m), nil
}

func (s *Service) view(m *Move) View {
	v := View{Move: m.clone()}
	if l := s.live[m.Stack]; l != nil {
		v.Live = *l
		v.Remaining = remaining(v.Move, v.Live, s.now())
	}
	return v
}

// Arrived is the ID of the move that brought the stack to host with its data, or
// "".
func (s *Service) Arrived(stack store.StackID, host string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.all[stack]; m != nil && m.To.ID == host && m.Finished {
		return m.ID
	}
	return ""
}

// write saves m. The caller holds s.mu.
func (s *Service) write(m *Move) error {
	data, err := json.Marshal(m)
	if err != nil || os.MkdirAll(s.dir, 0o700) != nil {
		return errStorage
	}
	// The name has to last too: a mark must never be on a host that the record
	// does not know.
	if s.save(filepath.Join(s.dir, string(m.Stack)+".json"), data) != nil {
		return errStorage
	}
	return nil
}

// heldName is a name that a running move keeps on one of its hosts.
type heldName struct {
	host, name string
	stack      store.StackID
}

// publish keeps what Holds reads, which takes no lock. The caller holds s.mu.
func (s *Service) publish() {
	var held []heldName
	for _, m := range s.all {
		if m.Active() {
			held = append(held, heldName{m.From.ID, m.Name, m.Stack}, heldName{m.To.ID, m.Name, m.Stack})
		}
	}
	s.held.Store(&held)
}

// Holds reports whether a running move of another stack than except keeps the
// name on the host: it ends there, or may be put back there.
func (s *Service) Holds(host, name string, except store.StackID) bool {
	held := s.held.Load()
	return held != nil && slices.ContainsFunc(*held, func(h heldName) bool {
		return h.host == host && h.name == name && h.stack != except
	})
}

// put saves m and has it worked on. The caller holds s.mu.
func (s *Service) put(m *Move) error {
	if err := s.write(m); err != nil {
		return err
	}
	s.all[m.Stack] = m
	s.publish()
	close(s.changed)
	s.changed = make(chan struct{})
	s.start(m.Stack)
	return nil
}

// change saves what f makes of the stack's move, if f allows it, and interrupts
// the step that is worked on.
func (s *Service) change(stack store.StackID, f func(*Move) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.broken || s.unread[stack]:
		return hostdeploy.ErrMoveUnread
	case s.life.Err() != nil:
		return errStopping
	case s.all[stack] == nil:
		return ErrNotFound
	}
	next := s.all[stack].clone()
	if err := f(&next); err != nil {
		return err
	}
	if err := s.put(&next); err != nil {
		return err
	}
	if interrupt := s.working[stack]; interrupt != nil {
		interrupt()
	}
	return nil
}

// advance is change for the worker: it applies only while the move is where the
// worker found it.
func (s *Service) advance(m Move, f func(*Move)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.all[m.Stack]
	if now == nil || now.ID != m.ID || now.State != m.State || now.Step != m.Step || now.Unasked != m.Unasked {
		return errChanged
	}
	next := now.clone()
	f(&next)
	return s.put(&next)
}

// StartInput is what a person confirmed.
type StartInput struct {
	Stack           store.StackID
	Review, Confirm string
	By              Person
}

// Start begins the reviewed move.
func (s *Service) Start(ctx context.Context, in StartInput) error {
	s.mu.Lock()
	r := s.reviews[in.Stack]
	if r == nil || r.ID != in.Review || !r.Ready() || s.now().Sub(r.At) > reviewLasts {
		s.mu.Unlock()
		return ErrNotReview
	}
	m := r.Move
	if in.Confirm != m.Name {
		s.mu.Unlock()
		return ErrConfirm
	}
	refused := r.Refused()
	s.mu.Unlock()
	if refused {
		return ErrRefused
	}
	release, err := s.work.Hold(ctx, in.Stack)
	if err != nil {
		return err
	}
	defer release()
	reasons, _ := s.work.Against(ctx, m)
	if i := slices.IndexFunc(reasons, func(r Reason) bool { return !r.Warning }); i >= 0 {
		return &SinceError{reasons[i]}
	}
	// The name is free on the target until the move says that it holds it.
	return s.work.Claim(m, m.To.ID, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.free(in.Stack); err != nil {
			return err
		}
		now := s.now().UTC()
		m.By, m.Started, m.Turn, m.State, m.Step = in.By, now, now, Moving, Survey
		if err := s.put(&m); err != nil {
			return err
		}
		delete(s.reviews, in.Stack)
		return nil
	})
}

// free refuses a stack that no move can begin for. The caller holds s.mu.
func (s *Service) free(stack store.StackID) error {
	switch m := s.all[stack]; {
	case s.broken || s.unread[stack]:
		return hostdeploy.ErrMoveUnread
	case s.life.Err() != nil:
		return errStopping
	case m != nil && m.Active():
		return ErrActive
	case m != nil && m.Left:
		return ErrLeft
	}
	return nil
}

// Cancel ends a move whose target has not changed, or a return that has changed
// nothing but the new host. unasked goes on without the new host's answer, which
// takes the stack's name.
func (s *Service) Cancel(stack store.StackID, id, confirm string, unasked bool) error {
	return s.change(stack, func(m *Move) error {
		now := s.now().UTC()
		switch {
		case unasked && confirm != m.Name:
			return ErrConfirm
		case m.ID != id:
			return ErrNotFound
		case unasked && m.State == Cancelling:
			m.Unasked, m.Why = true, nil
			return nil
		case !m.Active():
			return ErrNotFound
		case !m.Cancellable() || unasked:
			return ErrTooLate
		case m.State == Returning: // its mark may be there already
			m.Step = BackUndo
		case reached(*m, Mark):
			m.State = Cancelling
		default: // no host has a mark
			m.State, m.Ended = Cancelled, now
		}
		m.Why = nil
		return nil
	})
}

// Continue goes on with a move that waits for a person.
func (s *Service) Continue(stack store.StackID, id string) error {
	return s.change(stack, func(m *Move) error {
		if m.ID != id {
			return ErrNotFound
		}
		if !m.Waits() {
			return ErrNotWaiting
		}
		m.Why = nil
		for i := range m.Items {
			m.Items[i].Tries = 0
		}
		// A down that is settled without success is sent anew; one that is not
		// stays, and is asked about again.
		if m.Request != "" {
			if rec, err := s.work.Record(stack, m.Request); err == nil && !rec.Unresolved() && rec.Outcome != hostdeploy.OutcomeSucceeded {
				m.Request = ""
			}
		}
		return nil
	})
}

// Return begins the way back to the old copy, which the old host still has.
func (s *Service) Return(ctx context.Context, stack store.StackID, id, confirm string, by Person) error {
	s.mu.Lock()
	m := s.all[stack]
	s.mu.Unlock()
	if m != nil && confirm != m.Name {
		return ErrConfirm
	}
	if m == nil || m.ID != id || !m.Returnable() {
		return ErrNoReturn
	}
	if at, err := s.work.Target(stack); err != nil || at != m.To.ID {
		return cmp.Or(err, ErrNoReturn)
	}
	old, err := s.status(ctx, m.From.ID, *m, m.ID)
	if err != nil {
		return err
	}
	if old.GetState() != "marked" {
		return ErrNoReturn
	}
	release, err := s.work.Hold(ctx, stack)
	if err != nil {
		return err
	}
	defer release()
	return s.work.Claim(*m, m.From.ID, func() error {
		return s.change(stack, func(m *Move) error {
			if m.ID != id || !m.Returnable() {
				return ErrNoReturn
			}
			m.State, m.Step, m.Why, m.Request, m.Ended = Returning, BackDown, nil, "", time.Time{}
			m.BackID, m.By, m.Turn = newID(), by, s.now().UTC()
			return nil
		})
	})
}

// Unmark ends the mark of a move that Brine does not lead on a host, so that the
// stack can start there: that of an ended move, or of one Brine has no record
// of. A person has made sure that no other host runs the stack.
func (s *Service) Unmark(ctx context.Context, stack store.StackID, name, host, confirm string) error {
	if confirm == "" || confirm != name {
		return ErrConfirm
	}
	s.mu.Lock()
	err := s.free(stack)
	var own []string // the moves of this stack that leave a mark
	if m := s.all[stack]; m != nil {
		own = []string{m.ID, m.BackID}
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	state, err := s.HostState(ctx, stack, name, host)
	if err != nil {
		return err
	}
	if state == nil || !blocks(state) {
		return ErrNoMark
	}
	// A mark that no move of this stack left is that of one which had its name.
	if err := s.unmark(ctx, host, name, state.GetMoveId(), !slices.Contains(own, state.GetMoveId())); err != nil {
		return err
	}
	// Its stack may be there again already, set by hand as the new host was lost.
	at, err := s.work.Target(stack)
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.all[stack]; err == nil && m != nil && m.State == Done && m.ID == state.GetMoveId() && at == m.From.ID && host == at {
		next := m.clone()
		next.State, next.Ended = Returned, s.now().UTC()
		return s.put(&next)
	}
	return nil
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
