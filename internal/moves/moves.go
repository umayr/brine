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
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The states of a move. The first three hold the stack.
const (
	Moving     = "moving"
	Cancelling = "cancelling"
	Returning  = "returning" // to the old copy
	Done       = "done"
	Cancelled  = "cancelled"
	Refused    = "refused" // before anything was changed
	Returned   = "returned"
)

// The steps of a move, in order, and those of returning to the old copy.
const (
	Survey = "survey"
	Check  = "check"
	Down   = "down"
	Mark   = "mark"
	Copy   = "copy"
	Switch = "switch" // from here on it cannot be cancelled
	Finish = "finish"

	BackDown   = "back_down"
	BackMark   = "back_mark"
	BackSwitch = "back_switch"
	BackOpen   = "back_open"
	BackUndo   = "back_undo" // a return that was cancelled
)

// Steps are those of a move, in order.
var Steps = []string{Survey, Check, Down, Mark, Copy, Switch, Finish}

func reached(m Move, step string) bool {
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
	// StackID tells the stack from a later one of its name.
	Stack   string    `json:"stack"`
	StackID string    `json:"stack_id"`
	From    Host      `json:"from"`
	To      Host      `json:"to"`
	By      Person    `json:"by"`
	Started time.Time `json:"started"`
	// Turn is when it, or the return, asked for its hosts: the first goes first.
	Turn  time.Time `json:"turn"`
	Ended time.Time `json:"ended,omitzero"`
	State string    `json:"state"`
	Step  string    `json:"step"`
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
	var survey agentapi.MoveSurvey
	if protojson.Unmarshal(m.Survey, &survey) == nil && survey.GetHost().GetEngine() == agentapi.EngineKind_ENGINE_KIND_PODMAN {
		return "podman"
	}
	return "docker"
}

func (m Move) clone() Move {
	m.Items = slices.Clone(m.Items)
	return m
}

func (m Move) items() ([]*agentapi.MoveItem, error) {
	var survey agentapi.MoveSurvey
	if err := protojson.Unmarshal(m.Survey, &survey); err != nil {
		return nil, &Reason{Code: "record_unreadable", Detail: "the record of what is to be copied cannot be read"}
	}
	return survey.GetItems(), nil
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
	Survey(ctx context.Context, m Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error)
	Check(ctx context.Context, m Move, survey *agentapi.MoveSurvey) (*agentapi.MoveTarget, error)
	// Down sends an ordinary down of the stack to host. planned is given its
	// request ID before it is sent, and nothing is sent if it fails.
	Down(ctx context.Context, m Move, host string, planned func(request string) error) error
	// Record reads a request, and Settled follows one until nothing more will be
	// learned of it.
	Record(stack, request string) (*hostdeploy.Record, error)
	Settled(ctx context.Context, stack, request string) (*hostdeploy.Record, error)
	Target(stack string) (string, error)
	SetTarget(ctx context.Context, m Move, host string) error
	// Hold keeps requests of the stack from starting. A move that holds the stack
	// already does not stand in its way.
	Hold(ctx context.Context, stack string) (func(), error)
	// Tell records how a step ended: why is nil for a success.
	Tell(m Move, step string, why *Reason)
}

// Service keeps the moves, one private file for each stack, and works on them.
type Service struct {
	dir  string
	work Work
	now  func() time.Time
	// pause is the first wait after something that passes by itself.
	pause time.Duration

	mu sync.Mutex
	// all is by stack. unread are the stacks whose file cannot be read, and
	// broken says that the folder cannot.
	all     map[string]*Move
	unread  map[string]bool
	broken  bool
	live    map[string]*Live
	reviews map[string]*Review
	// working has the function that interrupts the step of each worker.
	working map[string]context.CancelFunc
	changed chan struct{} // closed and replaced at every change

	life context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup
}

// Open reads the moves kept in dir. Nothing is worked on before Run.
func Open(dir string, work Work) *Service {
	s := &Service{dir: dir, work: work, now: time.Now, pause: 2 * time.Second, all: map[string]*Move{}, unread: map[string]bool{},
		live: map[string]*Live{}, reviews: map[string]*Review{}, working: map[string]context.CancelFunc{}, changed: make(chan struct{})}
	s.life, s.stop = context.WithCancel(context.Background())
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.broken = !errors.Is(err, os.ErrNotExist)
		return s
	}
	for _, e := range entries {
		stack, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		var m Move
		if err != nil || json.Unmarshal(data, &m) != nil || m.Stack != stack || m.ID == "" || m.State == "" {
			s.unread[stack] = true
			continue
		}
		s.all[stack] = &m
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
func (s *Service) Held(stack string) error {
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
func (s *Service) Get(stack, stackID string) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken || s.unread[stack] {
		return View{}, hostdeploy.ErrMoveUnread
	}
	m := s.all[stack]
	if m == nil || m.StackID != stackID && !m.Active() && !m.Left {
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
func (s *Service) Arrived(stack, host string) string {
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
	tmp, err := os.CreateTemp(s.dir, ".move-*")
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
	if os.Rename(tmp.Name(), filepath.Join(s.dir, m.Stack+".json")) != nil {
		return errStorage
	}
	// The name has to last too: a mark must never be on a host that the record
	// does not know.
	folder, err := os.Open(s.dir)
	if err != nil {
		return errStorage
	}
	defer folder.Close()
	if folder.Sync() != nil {
		return errStorage
	}
	return nil
}

// put saves m and has it worked on. The caller holds s.mu.
func (s *Service) put(m *Move) error {
	if err := s.write(m); err != nil {
		return err
	}
	s.all[m.Stack] = m
	close(s.changed)
	s.changed = make(chan struct{})
	s.start(m.Stack)
	return nil
}

// change saves what f makes of the stack's move, if f allows it, and interrupts
// the step that is worked on.
func (s *Service) change(stack string, f func(*Move) error) error {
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
	Stack, Review, Confirm string
	By                     Person
}

// Start begins the reviewed move.
func (s *Service) Start(ctx context.Context, in StartInput) error {
	if in.Confirm == "" || in.Confirm != in.Stack {
		return ErrConfirm
	}
	s.mu.Lock()
	r := s.reviews[in.Stack]
	if r == nil || r.ID != in.Review || !r.Ready() || s.now().Sub(r.At) > reviewLasts {
		s.mu.Unlock()
		return ErrNotReview
	}
	m := r.Move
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
	if reasons, _ := s.work.Against(ctx, m); slices.ContainsFunc(reasons, func(r Reason) bool { return !r.Warning }) {
		return ErrRefused
	}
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
}

// free refuses a stack that no move can begin for. The caller holds s.mu.
func (s *Service) free(stack string) error {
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
func (s *Service) Cancel(stack, id, confirm string, unasked bool) error {
	if unasked && confirm != stack {
		return ErrConfirm
	}
	return s.change(stack, func(m *Move) error {
		now := s.now().UTC()
		switch {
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
func (s *Service) Continue(stack, id string) error {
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
func (s *Service) Return(ctx context.Context, stack, id, confirm string, by Person) error {
	if confirm == "" || confirm != stack {
		return ErrConfirm
	}
	s.mu.Lock()
	m := s.all[stack]
	s.mu.Unlock()
	if m == nil || m.ID != id || !m.Returnable() {
		return ErrNoReturn
	}
	if at, err := s.work.Target(stack); err != nil || at != m.To.ID {
		return cmp.Or(err, ErrNoReturn)
	}
	old, err := s.status(ctx, m.From.ID, stack, m.ID)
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
	return s.change(stack, func(m *Move) error {
		if m.ID != id || !m.Returnable() {
			return ErrNoReturn
		}
		m.State, m.Step, m.Why, m.Request, m.Ended = Returning, BackDown, nil, "", time.Time{}
		m.BackID, m.By, m.Turn = newID(), by, s.now().UTC()
		return nil
	})
}

// Unmark ends the mark of a move that Brine does not lead on a host, so that the
// stack can start there: that of an ended move, or of one Brine has no record
// of. A person has made sure that no other host runs the stack.
func (s *Service) Unmark(ctx context.Context, stack, host, confirm string) error {
	if confirm == "" || confirm != stack {
		return ErrConfirm
	}
	s.mu.Lock()
	err := s.free(stack)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	state, err := s.HostState(ctx, stack, host)
	if err != nil {
		return err
	}
	if state == nil || !blocks(state) {
		return ErrNoMark
	}
	if err := s.unmark(ctx, host, stack, state.GetMoveId()); err != nil {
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
	if _, err := rand.Read(b); err != nil {
		panic("secure randomness unavailable")
	}
	return hex.EncodeToString(b)
}
