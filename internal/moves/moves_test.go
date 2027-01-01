package moves

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

const (
	theStack = "notes"
	oldHost  = "local"
	newHost  = "host-0123456789abcdef0123456789abcdef"
)

// world is two hosts and what Brine has on disk. A fault can happen at every
// call that a move makes, before the host sees it and after it has acted.
type world struct {
	name  string // of the stack, where it is not its ID
	t     *testing.T
	dir   string
	save  func(string, []byte) error
	hosts map[string]*fakeHost
	size  *uint64

	mu       sync.Mutex
	target   string
	requests map[string]*hostdeploy.Record
	last     string // the last request
	sends    int
	event    int
	events   []string
	fault    func(n int, event string) error
	settle   func(*hostdeploy.Record)
	against  []Reason
	told     []Step
	svc      *Service
}

// fakeHost is one of the two hosts, with the client that faults go through.
type fakeHost struct {
	*hosttest.MoveHost
	name   string
	client agentapi.HostServiceClient
	stops  []*agentapi.MoveReason
}

// inWorld runs a test in a world with a clock of its own, on which waiting takes
// no time.
func inWorld(t *testing.T, test func(*testing.T, *world)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { test(t, newWorld(t)) })
}

func newWorld(t *testing.T) *world {
	size := uint64(64 << 20)
	w := &world{t: t, dir: filepath.Join(t.TempDir(), "moves"), hosts: map[string]*fakeHost{}, target: oldHost, requests: map[string]*hostdeploy.Record{}, size: &size,
		save: func(path string, data []byte) error { return os.WriteFile(path, data, 0o600) }}
	for _, id := range []string{oldHost, newHost} {
		h := &fakeHost{MoveHost: &hosttest.MoveHost{Data: map[string][]byte{}}, name: id}
		w.hosts[id] = h
		client, stop, err := h.Dial(grpc.WithUnaryInterceptor(w.unary(id)), grpc.WithStreamInterceptor(w.stream(id)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		h.client = client
	}
	old := w.hosts[oldHost]
	old.Runs = true
	old.Data = map[string][]byte{"notes_db": bytes.Repeat([]byte("row "), 200), "data/files": []byte("a file")}
	t.Cleanup(func() { w.svc.Stop() })
	return w
}

// at is called around everything the move asks for, and may fail it.
func (w *world) at(event string) error {
	w.mu.Lock()
	n, fault := w.event, w.fault
	w.event++
	w.events = append(w.events, event)
	w.mu.Unlock()
	w.safe()
	if fault == nil {
		return nil
	}
	return fault(n, event)
}

func short(method string) string { return method[strings.LastIndex(method, "/")+1:] }

func (w *world) unary(host string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, in, out any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		name := host + " " + short(method)
		if err := w.at("before " + name); err != nil {
			return err
		}
		if err := invoke(ctx, method, in, out, cc, opts...); err != nil {
			return err
		}
		return w.at("after " + name)
	}
}

func (w *world) stream(host string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, open grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		name := host + " " + short(method)
		if err := w.at("before " + name); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(ctx)
		inner, err := open(ctx, desc, cc, method, opts...)
		return &faultyStream{ClientStream: inner, w: w, name: name, cancel: cancel}, err
	}
}

type faultyStream struct {
	grpc.ClientStream
	w      *world
	name   string
	cancel context.CancelFunc
}

func (s *faultyStream) RecvMsg(m any) error {
	if err := s.ClientStream.RecvMsg(m); err != nil {
		return err
	}
	if err := s.w.at("after " + s.name); err != nil {
		s.cancel()
		return err
	}
	return nil
}

// may reports whether the host would start the stack with its data.
func (h *fakeHost) may() bool {
	h.Lock()
	defer h.Unlock()
	if h.name == newHost && h.State.GetMoveId() == "" {
		return false // nothing of it was ever there
	}
	return !blocks(h.State) && len(h.Data) > 0
}

// safe fails the test if both hosts could start the stack, or the old one lost
// data or was asked for more than a move may.
func (w *world) safe() {
	if w.hosts[oldHost].may() && w.hosts[newHost].may() {
		w.t.Errorf("both hosts may start the stack, after %v", w.recent())
	}
	old := w.hosts[oldHost]
	old.Lock()
	defer old.Unlock()
	if len(old.Data) != 2 {
		w.t.Error("the old host lost data")
	}
	for _, call := range old.Calls {
		if !slices.Contains([]string{"SurveyMove", "MarkMove", "MoveStatus", "ReadMoveData", "CancelMove"}, call) {
			w.t.Errorf("the old host was asked for %s", call)
		}
	}
}

func (w *world) recent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.events[max(0, len(w.events)-6):])
}

// ---- Brine's side

func (w *world) Client(host string) (agentapi.HostServiceClient, error) {
	if h := w.hosts[host]; h != nil {
		return h.client, nil
	}
	return nil, hosts.ErrNotFound
}

func (w *world) Against(context.Context, Move) ([]Reason, bool) { return w.against, true }

func (w *world) Claim(_ Move, _ string, take func() error) error { return take() }

func (w *world) Survey(_ context.Context, m Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	if err := w.at("before survey"); err != nil {
		return nil, err
	}
	h := w.hosts[m.From.ID]
	defer h.Called("SurveyMove")()
	out := &agentapi.MoveSurvey{Reasons: h.stops}
	files := uint64(3)
	for _, name := range []string{"notes_db", "data/files"} {
		i := &agentapi.MoveItem{Kind: "volume", Name: name, SizeBytes: w.size, FileCount: &files}
		if strings.Contains(name, "/") {
			i.Kind = "folder"
		}
		measuring(i)
		out.Items = append(out.Items, i)
	}
	return out, nil
}

func (w *world) Check(_ context.Context, m Move, _ *agentapi.MoveSurvey) (*agentapi.MoveTarget, error) {
	if err := w.at("before check"); err != nil {
		return nil, err
	}
	h := w.hosts[m.To.ID]
	h.Lock()
	defer h.Unlock()
	return &agentapi.MoveTarget{Reasons: h.stops}, nil
}

func (w *world) Down(ctx context.Context, m Move, host string, planned func(string) error) error {
	if err := w.at("before down plan"); err != nil {
		return err
	}
	id := newID()
	w.mu.Lock()
	w.requests[id] = &hostdeploy.Record{RequestID: id, State: hostdeploy.StateReviewed}
	w.last = id
	w.mu.Unlock()
	if err := planned(id); err != nil {
		return err
	}
	if err := w.at("before down " + host); err != nil {
		return err
	}
	h := w.hosts[host]
	h.Lock()
	h.Runs = false
	h.Unlock()
	w.mu.Lock()
	w.sends++
	rec := w.requests[id]
	rec.State, rec.Outcome = hostdeploy.StateRecorded, hostdeploy.OutcomeSucceeded
	if w.settle != nil {
		w.settle(rec)
	}
	w.mu.Unlock()
	return w.at("after down " + host)
}

func (w *world) Record(_ store.StackID, request string) (*hostdeploy.Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rec := w.requests[request]; rec != nil {
		out := *rec
		return &out, nil
	}
	return nil, hostdeploy.ErrNotFound
}

func (w *world) Settled(ctx context.Context, stack store.StackID, request string) (*hostdeploy.Record, error) {
	if err := w.at("before settled"); err != nil {
		return nil, err
	}
	return w.Record(stack, request)
}

func (w *world) Target(store.StackID) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.target, nil
}

func (w *world) SetTarget(_ context.Context, _ Move, host string) error {
	if err := w.at("before target"); err != nil {
		return err
	}
	w.mu.Lock()
	w.target = host
	w.mu.Unlock()
	return w.at("after target")
}

func (w *world) Hold(context.Context, store.StackID) (func(), error) { return func() {}, nil }

func (w *world) Tell(m Move, step Step, why *Reason) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := step
	if why != nil {
		line += ": " + Step(why.Code)
	}
	w.told = append(w.told, line)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// open starts Brine, after a kill with what is on disk.
func (w *world) open() {
	w.svc = Open(w.dir, w)
	w.svc.mu.Lock()
	w.svc.save = w.save
	for stack := range w.svc.all {
		w.svc.start(stack)
	}
	w.svc.mu.Unlock()
}

// kill ends Brine where it is: nothing is saved from here on.
func (w *world) kill() {
	w.disk(full)
	w.svc.mu.Lock()
	w.svc.stop()
	w.svc.mu.Unlock()
}

func full(string, []byte) error { return errors.New("the disk is full") }

func (w *world) disk(save func(string, []byte) error) {
	w.svc.mu.Lock()
	defer w.svc.mu.Unlock()
	w.svc.save = save
}

// until lets time pass until something is so.
func (w *world) until(done func() bool) {
	w.t.Helper()
	for range 3600 {
		synctest.Wait()
		if done() {
			return
		}
		time.Sleep(time.Second)
	}
	w.t.Fatalf("not within an hour: %+v after %v", w.now(), w.recent())
}

func (w *world) move() Move {
	return Move{Stack: theStack, Name: cmp.Or(w.name, theStack), Identity: "born", From: Host{oldHost, "This host"}, To: Host{newHost, "Attic"}}
}

// begin reviews and starts the move.
func (w *world) begin() {
	w.t.Helper()
	w.mu.Lock()
	fault := w.fault // a review has changed nothing: the faults are for the move
	w.fault = nil
	w.mu.Unlock()
	w.open()
	if err := w.svc.StartReview(w.move()); err != nil {
		w.t.Fatal(err)
	}
	r := w.reviewed()
	w.mu.Lock()
	w.fault, w.event, w.events = fault, 0, nil
	w.mu.Unlock()
	if err := w.svc.Start(context.Background(), StartInput{Stack: theStack, Review: r.ID, Confirm: cmp.Or(w.name, theStack), By: Person{Name: "ada"}}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) reviewed() (r Review) {
	w.t.Helper()
	w.until(func() (ok bool) {
		r, ok = w.svc.ReviewOf(theStack, "born")
		return ok && r.Ready()
	})
	return r
}

func (w *world) now() View {
	w.t.Helper()
	v, err := w.svc.Get(theStack, "born")
	if err != nil {
		w.t.Fatal(err)
	}
	return v
}

// rest waits until the move has ended or waits for a person, and starts Brine
// again whenever it was killed.
func (w *world) rest() (v View) {
	w.t.Helper()
	w.until(func() bool {
		if w.svc.life.Err() != nil {
			w.svc.Stop()
			w.open()
		}
		v = w.now()
		return !v.works()
	})
	w.safe()
	return v
}

// tells checks the outcomes that Brine was told.
func (w *world) tells(want ...Step) {
	w.t.Helper()
	synctest.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Equal(w.told, want) {
		w.t.Errorf("told %v, not %v", w.told, want)
	}
}

// honest fails the test unless the page's word is what the hosts have.
func (w *world) honest(v View) {
	w.t.Helper()
	w.safe()
	old, fresh := w.hosts[oldHost], w.hosts[newHost]
	at, _ := w.Target(theStack)
	switch v.State {
	case Done:
		if at != newHost || !fresh.may() || old.may() || !bytes.Equal(fresh.Data["notes_db"], old.Data["notes_db"]) || !bytes.Equal(fresh.Data["data/files"], old.Data["data/files"]) {
			w.t.Errorf("not done: target %s, new %v, old %v", at, fresh.State, old.State)
		}
	case Cancelled, Returned:
		if at != oldHost || !old.may() || fresh.may() {
			w.t.Errorf("not %s: target %s, new %v, old %v", v.State, at, fresh.State, old.State)
		}
		if v.State == Cancelled && !v.Left && len(fresh.Data) != 0 {
			w.t.Error("the new host still has copies")
		}
	}
	held := w.svc.Held(theStack)
	if v.Active() != errors.Is(held, hostdeploy.ErrStackMoving) {
		w.t.Errorf("%s holds the stack: %v", v.State, held)
	}
}

func TestMoveAndReturn(t *testing.T) { inWorld(t, moveAndReturn) }

func moveAndReturn(t *testing.T, w *world) {
	w.save = ownerfile.Replace
	w.begin()
	v := w.rest()
	if v.State != Done || !v.Finished || v.Ended.IsZero() || v.DownAt.IsZero() {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
	w.tells(Survey, Check, Down, Mark, Copy, Switch, Finish)
	if w.svc.Arrived(theStack, newHost) != v.ID || w.svc.Arrived(theStack, oldHost) != "" {
		t.Error("the move that brought the stack is not known")
	}
	if err := w.svc.Return(t.Context(), theStack, v.ID, "note", Person{}); !errors.Is(err, ErrConfirm) {
		t.Errorf("returned without the name: %v", err)
	}
	w.hosts[newHost].Runs = true
	must(t, w.svc.Return(t.Context(), theStack, v.ID, theStack, Person{Name: "ada"}))
	v = w.rest()
	if v.State != Returned || w.hosts[newHost].Runs || !blocks(w.hosts[newHost].State) || len(w.hosts[newHost].Data) != 2 {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
}

// A return that is cancelled leaves the stack on the new host, able to start.
func TestCancelOfAReturn(t *testing.T) {
	for _, runs := range []bool{false, true} {
		inWorld(t, func(t *testing.T, w *world) {
			w.begin()
			v := w.rest()
			w.hosts[newHost].Runs = runs
			var once sync.Once
			var cancelled error
			w.mu.Lock()
			w.fault = func(_ int, event string) error {
				if event == "after "+newHost+" MarkMove" {
					once.Do(func() { cancelled = w.svc.Cancel(theStack, v.ID, "", false) })
				}
				return nil
			}
			w.mu.Unlock()
			must(t, w.svc.Return(t.Context(), theStack, v.ID, theStack, Person{}))
			if v = w.rest(); cancelled != nil || v.State != Done {
				t.Fatalf("%v: %+v", cancelled, v)
			}
			w.honest(v)
		})
	}
}

// faults are what can go wrong at any call.
func (w *world) faults() map[string]func() error {
	lost := status.Error(codes.Unavailable, "the link is gone")
	return map[string]func() error{
		"link": func() error { return lost },
		"brine": func() error {
			w.kill()
			return lost
		},
		"agents": func() error {
			for _, h := range w.hosts {
				h.Lock()
				h.Halved = true
				h.Unlock()
			}
			return nil
		},
	}
}

// everywhere runs play once for each fault at each call of a play without one.
func everywhere(t *testing.T, play func(*testing.T, *world) View, want ...State) {
	count := 0
	inWorld(t, func(t *testing.T, w *world) {
		play(t, w)
		count = w.event
	})
	if count < 10 {
		t.Fatalf("only %d calls", count)
	}
	for _, kind := range []string{"link", "brine", "agents"} {
		for n := range count {
			t.Run(fmt.Sprintf("%s/%d", kind, n), func(t *testing.T) {
				t.Parallel()
				inWorld(t, func(t *testing.T, w *world) {
					fault := w.faults()[kind]
					w.fault = func(at int, event string) error {
						if at == n {
							t.Logf("%s at %q", kind, event)
							return fault()
						}
						return nil
					}
					v := play(t, w)
					if !slices.Contains(want, v.State) || v.Why != nil {
						t.Errorf("%s at %s, waits for %v", v.State, v.Step, v.Why)
					}
					w.honest(v)
				})
			})
		}
	}
}

func TestMoveSurvivesEveryInterruption(t *testing.T) {
	everywhere(t, func(t *testing.T, w *world) View { w.begin(); return w.rest() }, Done)
}

func TestReturnSurvivesEveryInterruption(t *testing.T) {
	everywhere(t, func(t *testing.T, w *world) View {
		fault := w.fault
		w.fault = nil
		w.begin()
		v := w.rest()
		w.mu.Lock()
		w.fault, w.event, w.events = fault, 0, nil
		w.mu.Unlock()
		w.hosts[newHost].Runs = true
		// The first call is the person's own, who tries again.
		for range 3 {
			if w.svc.life.Err() != nil {
				w.rest()
			}
			if w.svc.Return(t.Context(), theStack, v.ID, theStack, Person{}) == nil {
				break
			}
		}
		return w.rest()
	}, Returned)
}

// A cancel that arrives at any point either ends the move with the old host free
// to start, or comes too late and the move ends on the new one.
func TestCancelAtEveryStep(t *testing.T) {
	count := 0
	inWorld(t, func(t *testing.T, w *world) {
		w.begin()
		w.rest()
		count = w.event
	})
	for n := range count {
		for _, kind := range []string{"", "link", "brine", "agents"} {
			t.Run(fmt.Sprintf("%d%s", n, kind), func(t *testing.T) {
				t.Parallel()
				inWorld(t, func(t *testing.T, w *world) {
					var cancelled error
					asked := make(chan struct{})
					w.fault = func(at int, event string) error {
						if at == n {
							t.Logf("cancel at %q", event)
							id := w.now().ID
							cancelled = w.svc.Cancel(theStack, id, "", false)
							close(asked)
							if kind != "" {
								return w.faults()[kind]()
							}
						}
						if at == n+3 && kind != "" {
							return w.faults()[kind]()
						}
						return nil
					}
					w.begin()
					<-asked
					v := w.rest()
					switch {
					case cancelled == nil && v.State == Cancelled && !v.Left:
					case errors.Is(cancelled, ErrTooLate) && v.State == Done:
					default:
						t.Errorf("cancel said %v, and the move is %s at %s, left %v, why %v", cancelled, v.State, v.Step, v.Left, v.Why)
					}
					if v.State == Cancelled && w.hosts[oldHost].State != nil && w.hosts[oldHost].State.State != "cancelled" {
						t.Error("the old host still has the mark")
					}
					if !w.hosts[oldHost].Runs { // a cancel before the down leaves it running
						w.honest(v)
					}
				})
			})
		}
	}
}

func TestCopyThatDiffersWaitsForAPerson(t *testing.T) { inWorld(t, copyThatDiffersWaitsForAPerson) }

func copyThatDiffersWaitsForAPerson(t *testing.T, w *world) {
	w.hosts[newHost].Spoil = 1
	w.begin()
	v := w.rest()
	if v.State != Moving || v.Step != Copy || v.Why == nil || v.Why.Code != "copy_differs" {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
	if slices.ContainsFunc(v.Items, func(i Item) bool { return i.State == "written" }) {
		t.Errorf("a copy that differs is still shown as one: %+v", v.Items)
	}
	w.tells(Survey, Check, Down, Mark, "copy: copy_differs")
	must(t, w.svc.Continue(theStack, v.ID))
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
}

// A step that fails while the disk is full is tried again slowly, not in a loop.
func TestAFailureThatCannotBeSavedIsNotRepeatedAtOnce(t *testing.T) {
	inWorld(t, aFailureThatCannotBeSavedIsNotRepeatedAtOnce)
}

func aFailureThatCannotBeSavedIsNotRepeatedAtOnce(t *testing.T, w *world) {
	tries := 0
	w.fault = func(_ int, event string) error {
		if event != "before "+newHost+" MarkMove" {
			return nil
		}
		tries++
		w.disk(full)
		return status.Error(codes.InvalidArgument, "refused")
	}
	w.begin()
	time.Sleep(29 * time.Second)
	synctest.Wait()
	if v := w.now(); v.Trouble != "Brine cannot save the record of the move" {
		t.Fatalf("the page does not say why the move stands still: %+v", v)
	}
	if tries != 4 { // after 2, 4 and 8 seconds
		t.Errorf("tried %d times", tries)
	}
	w.mu.Lock()
	w.fault = func(_ int, event string) error {
		if event == "before "+newHost+" MarkMove" {
			return status.Error(codes.InvalidArgument, "refused")
		}
		return nil
	}
	w.mu.Unlock()
	w.disk(w.save)
	if v := w.rest(); v.Why == nil {
		t.Fatalf("%+v", v)
	}
}

// A person is told once of a host that stays away, and the move goes on when it
// is back.
func TestAHostThatStaysAwayIsToldOnce(t *testing.T) { inWorld(t, aHostThatStaysAwayIsToldOnce) }

func aHostThatStaysAwayIsToldOnce(t *testing.T, w *world) {
	var away atomic.Bool
	away.Store(true)
	w.fault = func(_ int, event string) error {
		if away.Load() && event == "before "+newHost+" MoveStatus" {
			return status.Error(codes.Unavailable, "away")
		}
		return nil
	}
	w.begin()
	time.Sleep(quiet)
	w.tells(Survey, Check, Down)
	time.Sleep(3 * quiet)
	w.tells(Survey, Check, Down, "mark: no_progress")
	if v := w.now(); v.Trouble != "Attic is not connected" || v.Why != nil {
		t.Errorf("%+v", v)
	}
	away.Store(false)
	if v := w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
}

func TestCopyThatIsAlwaysCutShortWaits(t *testing.T) { inWorld(t, copyThatIsAlwaysCutShortWaits) }

func copyThatIsAlwaysCutShortWaits(t *testing.T, w *world) {
	w.fault = func(_ int, event string) error {
		if event == "after "+oldHost+" ReadMoveData" {
			return status.Error(codes.Unavailable, "gone")
		}
		return nil
	}
	w.begin()
	v := w.rest()
	if v.Why == nil || v.Why.Code != "copy_interrupted" || v.Why.Name != "notes_db" {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
	w.mu.Lock()
	w.fault = nil
	w.mu.Unlock()
	must(t, w.svc.Continue(theStack, v.ID))
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
}

func TestUnknownDownWaitsForAPerson(t *testing.T) { inWorld(t, unknownDownWaitsForAPerson) }

func unknownDownWaitsForAPerson(t *testing.T, w *world) {
	w.settle = func(r *hostdeploy.Record) { r.Outcome = hostdeploy.OutcomeUnknown }
	w.begin()
	v := w.rest()
	if v.Step != Down || v.Why == nil || v.Why.Code != "down_unknown" || w.hosts[oldHost].State != nil {
		t.Fatalf("%+v", v)
	}
	// Going on without having settled it asks again and sends nothing.
	must(t, w.svc.Continue(theStack, v.ID))
	if v = w.rest(); v.Why == nil || w.sends != 1 {
		t.Fatalf("%+v, sent %d", v, w.sends)
	}
	w.mu.Lock()
	w.settle = nil
	w.requests[w.last].Acknowledged = true
	w.mu.Unlock()
	must(t, w.svc.Continue(theStack, v.ID))
	if v = w.rest(); v.State != Done || w.sends != 2 {
		t.Fatalf("%+v, sent %d", v, w.sends)
	}
	w.honest(v)
}

// Whatever changed since the review ends the move before the app is stopped.
func TestStartAsksAgain(t *testing.T) {
	for name, change := range map[string]func(*world){
		"old host": func(w *world) { w.hosts[oldHost].stops = []*agentapi.MoveReason{{Code: "volume_in_use"}} },
		"new host": func(w *world) { w.hosts[newHost].stops = []*agentapi.MoveReason{{Code: "disk_space"}} },
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.open()
				must(t, w.svc.StartReview(w.move()))
				r := w.reviewed()
				change(w)
				must(t, w.svc.Start(t.Context(), StartInput{Stack: theStack, Review: r.ID, Confirm: theStack}))
				v := w.rest()
				if v.State != Refused || v.Why == nil || v.Why.Host == "" || !w.hosts[oldHost].Runs || w.svc.Held(theStack) != nil {
					t.Fatalf("%+v", v)
				}
			})
		})
	}
}

func TestStartNeedsAReviewWithoutRefusals(t *testing.T) { inWorld(t, startNeedsAReviewWithoutRefusals) }

func startNeedsAReviewWithoutRefusals(t *testing.T, w *world) {
	w.open()
	start := func(review, confirm string) error {
		return w.svc.Start(t.Context(), StartInput{Stack: theStack, Review: review, Confirm: confirm})
	}
	if err := start("", theStack); !errors.Is(err, ErrNotReview) {
		t.Errorf("started without a review: %v", err)
	}
	w.against = []Reason{{Code: "agent_source", Detail: "a"}}
	w.hosts[oldHost].stops = []*agentapi.MoveReason{{Code: "snapshots_stay", Warning: true}, {Code: "volume_in_use"}}
	w.hosts[newHost].stops = []*agentapi.MoveReason{{Code: "disk_space"}}
	must(t, w.svc.StartReview(w.move()))
	r := w.reviewed()
	var codes []string
	for _, why := range r.Reasons {
		codes = append(codes, why.Code)
	}
	if want := []string{"agent_source", "volume_in_use", "snapshots_stay", "disk_space"}; !slices.Equal(codes, want) {
		t.Errorf("not all reasons at once: %v", codes)
	}
	if err := start(r.ID, theStack); !errors.Is(err, ErrRefused) {
		t.Errorf("started a refused move: %v", err)
	}
	w.against, w.hosts[oldHost].stops, w.hosts[newHost].stops = nil, nil, nil
	must(t, w.svc.StartReview(w.move()))
	if err := start(r.ID, theStack); !errors.Is(err, ErrNotReview) {
		t.Errorf("started an older review: %v", err)
	}
	r = w.reviewed()
	if err := start(r.ID, "Notes"); !errors.Is(err, ErrConfirm) {
		t.Errorf("started without the name: %v", err)
	}
	w.against = []Reason{{Code: "stays", Warning: true}, {Code: "host_unavailable", Host: "nas", Detail: "it does not answer", Remedy: "try again"}}
	if err := start(r.ID, theStack); err == nil || err.Error() != "nothing was moved: on nas, it does not answer; try again" {
		t.Errorf("what is wrong since the review is not said: %v", err)
	}
	w.against = nil
	must(t, start(r.ID, theStack))
	if err := w.svc.StartReview(w.move()); !errors.Is(err, ErrActive) && w.now().Active() {
		t.Errorf("a second move was reviewed: %v", err)
	}
	w.rest()
}

// A review that a host could not answer says why in the host's words, or that
// it did not answer.
func TestAReviewSaysWhatTheHostSaid(t *testing.T) {
	for detail, want := range map[string]string{
		"listing containers: no such container": "listing containers: no such container",
		"":                                      "it is busy or does not answer in time",
	} {
		inWorld(t, func(t *testing.T, w *world) {
			w.fault = func(_ int, event string) error {
				if event == "before survey" {
					return &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "engine_unavailable", Detail: detail}}
				}
				return nil
			}
			w.open()
			must(t, w.svc.StartReview(w.move()))
			r := w.reviewed()
			if len(r.Reasons) != 1 || r.Reasons[0].Code != "host_unavailable" || r.Reasons[0].Detail != want || r.Reasons[0].Remedy == "" {
				t.Errorf("%q: %+v", detail, r.Reasons)
			}
		})
	}
}

// A host takes part in one move at a time, and the later one says which it waits
// for.
func TestTwoMovesTakeTurns(t *testing.T) { inWorld(t, twoMovesTakeTurns) }

func twoMovesTakeTurns(t *testing.T, w *world) {
	block := make(chan struct{})
	w.fault = func(_ int, event string) error {
		if event == "before "+newHost+" FinishMove" {
			<-block
		}
		return nil
	}
	w.begin()
	other := w.move()
	other.ID, other.Stack, other.Name, other.State, other.Step, other.Turn = newID(), "wiki", "wiki", Moving, Switch, time.Now().Add(time.Minute)
	other.From, other.To = Host{newHost, "Attic"}, Host{"host-third", "Shed"}
	w.svc.mu.Lock()
	err := w.svc.put(&other)
	w.svc.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	if v, err := w.svc.Get("wiki", "born"); err != nil || v.Behind != theStack || v.Step != Switch || w.now().Step != Finish {
		t.Fatalf("the second move did not wait: %+v %v", v, err)
	}
	close(block)
	if v := w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.until(func() bool { at, _ := w.Target(""); return at == "host-third" })
}

// While the new host cannot be asked, the old one is freed only on a person's
// word, and its copies are deleted once it is back.
func TestCancelWithoutTheNewHost(t *testing.T) { inWorld(t, cancelWithoutTheNewHost) }

func cancelWithoutTheNewHost(t *testing.T, w *world) {
	w.hosts[newHost].Spoil = 1
	w.begin()
	v := w.rest()
	var away atomic.Bool
	away.Store(true)
	w.mu.Lock()
	w.fault = func(_ int, event string) error {
		if away.Load() && strings.Contains(event, "before "+newHost) {
			return status.Error(codes.Unavailable, "away")
		}
		return nil
	}
	w.mu.Unlock()
	must(t, w.svc.Cancel(theStack, v.ID, "", false))
	w.until(func() bool { return w.now().Trouble != "" })
	if w.hosts[oldHost].may() || w.now().State != Cancelling {
		t.Fatal("the old host was freed without the new one's answer")
	}
	if err := w.svc.Cancel(theStack, v.ID, "", true); !errors.Is(err, ErrConfirm) {
		t.Fatalf("went on without the name: %v", err)
	}
	must(t, w.svc.Cancel(theStack, v.ID, theStack, true))
	w.until(func() bool { return w.now().State == Cancelled })
	if v := w.now(); !v.Left || !w.hosts[oldHost].may() || w.svc.Held(theStack) != nil {
		t.Fatalf("%+v", v)
	}
	if err := w.svc.StartReview(w.move()); !errors.Is(err, ErrLeft) {
		t.Errorf("a new move was reviewed over the old copies: %v", err)
	}
	away.Store(false)
	w.honest(w.rest())
}

// A record of a backup taken before the switch must not free the old host.
func TestCancelOfAnOlderRecordOfAFinishedMove(t *testing.T) {
	inWorld(t, cancelOfAnOlderRecordOfAFinishedMove)
}

func cancelOfAnOlderRecordOfAFinishedMove(t *testing.T, w *world) {
	w.hosts[newHost].Spoil = 1
	w.begin()
	v := w.rest()
	saved, err := os.ReadFile(filepath.Join(w.dir, theStack+".json"))
	if err != nil {
		t.Fatal(err)
	}
	must(t, w.svc.Continue(theStack, v.ID))
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.svc.Stop()
	w.target = oldHost
	must(t, os.WriteFile(filepath.Join(w.dir, theStack+".json"), saved, 0o600))
	w.open()
	must(t, w.svc.Cancel(theStack, v.ID, "", false))
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
}

func TestUnmark(t *testing.T) { inWorld(t, unmark) }

func unmark(t *testing.T, w *world) {
	w.begin()
	v := w.rest()
	if err := w.svc.Unmark(t.Context(), theStack, theStack, newHost, theStack); !errors.Is(err, ErrNoMark) {
		t.Errorf("unmarked the host that runs it: %v", err)
	}
	// The new host is lost, and somebody has set the target back by hand.
	w.target = oldHost
	w.hosts[newHost].Data = nil
	if err := w.svc.Unmark(t.Context(), theStack, theStack, oldHost, ""); !errors.Is(err, ErrConfirm) {
		t.Errorf("unmarked without the name: %v", err)
	}
	must(t, w.svc.Unmark(t.Context(), theStack, theStack, oldHost, theStack))
	if v = w.now(); v.State != Returned || !w.hosts[oldHost].may() {
		t.Fatalf("%+v", v)
	}
	if w.hosts[oldHost].Another {
		t.Error("the stack that moved was taken for another one")
	}
}

// A later stack of the same name has no record of the move whose mark is in its
// way: the host is told that what it kept is not this stack's.
func TestUnmarkForAnotherStack(t *testing.T) { inWorld(t, unmarkForAnother) }

func unmarkForAnother(t *testing.T, w *world) {
	w.begin()
	w.rest()
	w.hosts[newHost].Data = nil // the moved stack is gone from there
	must(t, w.svc.Unmark(t.Context(), "_later", theStack, oldHost, theStack))
	if !w.hosts[oldHost].Another || !w.hosts[oldHost].may() {
		t.Fatalf("another %t", w.hosts[oldHost].Another)
	}
}

func TestUnreadableRecordHoldsTheStack(t *testing.T) { inWorld(t, unreadableRecordHoldsTheStack) }

func unreadableRecordHoldsTheStack(t *testing.T, w *world) {
	must(t, os.MkdirAll(w.dir, 0o700))
	must(t, os.WriteFile(filepath.Join(w.dir, theStack+".json"), []byte("{"), 0o600))
	w.open()
	if err := w.svc.Held(theStack); !errors.Is(err, hostdeploy.ErrMoveUnread) {
		t.Errorf("held %v", err)
	}
	if err := w.svc.StartReview(w.move()); !errors.Is(err, hostdeploy.ErrMoveUnread) {
		t.Errorf("reviewed %v", err)
	}
	if err := w.svc.Held("other"); err != nil {
		t.Errorf("another stack is held: %v", err)
	}
}

func TestRemaining(t *testing.T) {
	size := uint64(100 << 20)
	start := time.Now()
	m := Move{Step: Copy, Items: []Item{{Name: "a", Size: &size, State: "verified"}, {Name: "b", Size: &size, State: "writing"}}}
	l := Live{Item: "b", Bytes: 50 << 20, moved: 50 << 20, since: start}
	if got := remaining(m, l, start.Add(5*time.Second)); got != 0 {
		t.Errorf("an estimate after five seconds: %v", got)
	}
	if got := remaining(m, l, start.Add(50*time.Second)); got.Round(time.Second) != 150*time.Second {
		t.Errorf("%v left", got)
	}
	m.Items[1].Size = nil
	if got := remaining(m, l, start.Add(50*time.Second)); got != 0 {
		t.Errorf("an estimate for an unknown size: %v", got)
	}
}

func TestPassing(t *testing.T) {
	for err, want := range map[error]bool{
		status.Error(codes.Unavailable, ""):     true,
		io.ErrUnexpectedEOF:                     true,
		errStorage:                              true,
		status.Error(codes.InvalidArgument, ""): false,
		hostdeploy.ErrStackGone:                 false,
		&Reason{Code: "down_unknown"}:           false,
		errors.New("anything else"):             false,
	} {
		if passing(err) != want {
			t.Errorf("passing(%v) is not %v", err, want)
		}
	}
}

// kept is a record as it is on disk.
const kept = `{"id":"m1","stack":"notes","stack_id":"born","from":{"id":"local","name":"This host"},"to":{"id":"host-2","name":"Attic"},"by":{"By":"user:ada","Name":"ada","Via":"cookie"},` +
	`"started":"2030-01-01T00:00:00Z","turn":"2030-01-01T00:00:00Z","ended":"2030-01-01T01:00:00Z","state":"returning","step":"back_down","why":{"code":"down_failed","warning":true,"host":"Attic","kind":"volume","name":"v","detail":"d","remedy":"r"},` +
	`"request":"r1","items":[{"kind":"volume","name":"v","size_bytes":1,"files":2,"state":"verified","tries":3}],"survey":{"items":[]},"down_at":"2030-01-01T00:10:00Z","finished":true,"unasked":true,"left":true,"back_id":"m2"}`

func TestTheRecordKeepsItsForm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, theStack+".json")
	must(t, os.WriteFile(path, []byte(kept), 0o600))
	s := Open(dir, nil)
	must(t, s.write(s.all[theStack]))
	// Only the name is new: before stacks had IDs, it was the key.
	want := strings.Replace(kept, `"stack":"notes",`, `"stack":"notes","name":"notes",`, 1)
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Errorf("written again as\n%s", got)
	}
}

// A move is kept by the stack's ID, also when that is another stack's name.
func TestAMoveIsKeptByTheStacksID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.name = "other"
		w.begin()
		if w.svc.Held(theStack) == nil {
			t.Fatal("the stack is not held")
		}
		if err := w.svc.Held("other"); err != nil {
			t.Fatal("its name is held as an ID", err)
		}
	})
}

// A move does not wait for a job: it stops and says which.
func TestAMoveARunIsInTheWayOfIsNotTriedAgainByItself(t *testing.T) {
	err := on("local", &hostdeploy.HeldError{Runs: []hostdeploy.HeldRun{{Job: "backup"}}})
	if passing(err) {
		t.Error("tried again by itself")
	}
	why := Move{From: Host{ID: "local", Name: "This host"}}.reasonOf(err)
	if why.Code != "job_running" || why.Host != "This host" || why.Detail != "Job backup is running. Try again once its run has ended." {
		t.Errorf("%+v", why)
	}
}
