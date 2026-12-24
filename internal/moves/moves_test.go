package moves

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

const (
	theStack = "notes"
	oldHost  = "local"
	newHost  = "host-0123456789abcdef0123456789abcdef"
)

// world is two hosts and what Brine has on disk. A fault can happen at every
// call that a move makes, before the host sees it and after it has acted.
type world struct {
	t     *testing.T
	dir   string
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
	told     []string
	svc      *Service
}

// fakeHost keeps the contract of agent.proto for one stack.
type fakeHost struct {
	agentapi.UnimplementedHostServiceServer
	w      *world
	name   string
	client agentapi.HostServiceClient

	mu     sync.Mutex
	data   map[string][]byte
	runs   bool
	state  *agentapi.MoveState
	spoil  int  // copies that arrive changed
	halved bool // the next finish or cancel is cut short
	calls  []string
	stops  []*agentapi.MoveReason
}

func newWorld(t *testing.T) *world {
	size := uint64(64 << 20)
	w := &world{t: t, dir: filepath.Join(t.TempDir(), "moves"), hosts: map[string]*fakeHost{}, target: oldHost, requests: map[string]*hostdeploy.Record{}, size: &size}
	for _, id := range []string{oldHost, newHost} {
		h := &fakeHost{w: w, name: id, data: map[string][]byte{}}
		w.hosts[id] = h
		listener := bufconn.Listen(1 << 20)
		server := grpc.NewServer()
		agentapi.RegisterHostServiceServer(server, h)
		go server.Serve(listener)
		conn, err := grpc.NewClient("passthrough:"+id, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithUnaryInterceptor(w.unary), grpc.WithStreamInterceptor(w.stream))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(); server.Stop() })
		h.client = agentapi.NewHostServiceClient(conn)
	}
	old := w.hosts[oldHost]
	old.runs = true
	old.data = map[string][]byte{"notes_db": bytes.Repeat([]byte("row "), 200), "data/files": []byte("a file")}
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

func (w *world) unary(ctx context.Context, method string, in, out any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	name := cc.Target()[len("passthrough:"):] + " " + short(method)
	if err := w.at("before " + name); err != nil {
		return err
	}
	if err := invoke(ctx, method, in, out, cc, opts...); err != nil {
		return err
	}
	return w.at("after " + name)
}

func (w *world) stream(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, open grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	name := cc.Target()[len("passthrough:"):] + " " + short(method)
	if err := w.at("before " + name); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	inner, err := open(ctx, desc, cc, method, opts...)
	return &faultyStream{ClientStream: inner, w: w, name: name, cancel: cancel}, err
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
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.name == newHost && h.state.GetMoveId() == "" {
		return false // nothing of it was ever there
	}
	return !blocks(h.state) && len(h.data) > 0
}

// safe fails the test if both hosts could start the stack, or the old one lost
// data or was asked for more than a move may.
func (w *world) safe() {
	if w.hosts[oldHost].may() && w.hosts[newHost].may() {
		w.t.Errorf("both hosts may start the stack, after %v", w.recent())
	}
	old := w.hosts[oldHost]
	old.mu.Lock()
	defer old.mu.Unlock()
	if len(old.data) != 2 {
		w.t.Error("the old host lost data")
	}
	for _, call := range old.calls {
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

// ---- the host's side

func (h *fakeHost) called(call string) func() {
	h.mu.Lock()
	h.calls = append(h.calls, call)
	return h.mu.Unlock
}

func refuse(reason string) *agentapi.MoveAnswer {
	return &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: reason, Detail: "refused: " + reason}}}
}

func (h *fakeHost) answer() *agentapi.MoveAnswer {
	return &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_State{State: proto.Clone(h.state).(*agentapi.MoveState)}}
}

func (h *fakeHost) MoveStatus(context.Context, *agentapi.MoveStatusRequest) (*agentapi.MoveStatusResponse, error) {
	defer h.called("MoveStatus")()
	if h.state == nil {
		return &agentapi.MoveStatusResponse{Answer: refuse("not_found")}, nil
	}
	return &agentapi.MoveStatusResponse{Answer: h.answer()}, nil
}

func (h *fakeHost) MarkMove(_ context.Context, in *agentapi.MarkMoveRequest) (*agentapi.MarkMoveResponse, error) {
	defer h.called("MarkMove")()
	switch {
	case h.runs:
		return &agentapi.MarkMoveResponse{Answer: refuse("move_state")}, nil
	case h.state.GetMoveId() == in.GetMoveId():
		if h.state.GetState() != "marked" || len(h.state.GetItems()) != len(in.GetItems()) {
			return &agentapi.MarkMoveResponse{Answer: refuse("move_state")}, nil
		}
		return &agentapi.MarkMoveResponse{Answer: h.answer()}, nil
	case blocks(h.state):
		return &agentapi.MarkMoveResponse{Answer: refuse("stack_moving")}, nil
	}
	h.state = &agentapi.MoveState{MoveId: in.GetMoveId(), Role: in.GetRole(), State: "marked", OtherHost: in.GetOtherHost()}
	for _, i := range in.GetItems() {
		state := &agentapi.MoveItemState{Item: i}
		if in.GetRole() == agentapi.MoveRole_MOVE_ROLE_TARGET {
			state.State = "waiting"
		}
		h.state.Items = append(h.state.Items, state)
	}
	return &agentapi.MarkMoveResponse{Answer: h.answer()}, nil
}

// item is the state of what ref names, or nil if this host has no such mark.
func (h *fakeHost) item(ref *agentapi.MoveItemRef) *agentapi.MoveItemState {
	if h.state.GetMoveId() != ref.GetMoveId() || h.state.GetState() != "marked" {
		return nil
	}
	for _, i := range h.state.GetItems() {
		if i.GetItem().GetName() == ref.GetName() {
			return i
		}
	}
	return nil
}

func (h *fakeHost) ReadMoveData(in *agentapi.ReadMoveDataRequest, out agentapi.HostService_ReadMoveDataServer) error {
	unlock := h.called("ReadMoveData")
	known, data := h.item(in.GetItem()) != nil, h.data[in.GetItem().GetName()]
	unlock()
	if !known {
		return out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Refusal{Refusal: refuse("move_state").GetRefusal()}})
	}
	for chunk := range slices.Chunk(data, 300) {
		if err := out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_Chunk{Chunk: chunk}}); err != nil {
			return err
		}
	}
	sum := sha256.Sum256(data)
	return out.Send(&agentapi.ReadMoveDataResponse{Part: &agentapi.ReadMoveDataResponse_End{End: &agentapi.ReadMoveDataEnd{Sha256: sum[:], StreamBytes: uint64(len(data))}}})
}

func (h *fakeHost) WriteMoveData(in agentapi.HostService_WriteMoveDataServer) error {
	first, err := in.Recv()
	if err != nil {
		return err
	}
	ref := first.GetBegin()
	unlock := h.called("WriteMoveData")
	item := h.item(ref)
	if item == nil {
		unlock()
		return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: refuse("move_state")})
	}
	item.State = "writing"
	delete(h.data, ref.GetName())
	unlock()
	var data []byte
	for {
		m, err := in.Recv()
		if err != nil {
			return status.Error(codes.Canceled, "cut short")
		}
		if end := m.GetEnd(); end != nil {
			h.mu.Lock()
			defer h.mu.Unlock()
			if item = h.item(ref); item == nil || end.GetStreamBytes() != uint64(len(data)) {
				return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: refuse("copy_failed")})
			}
			if h.spoil > 0 {
				h.spoil--
				data[0]++
			}
			h.data[ref.GetName()] = data
			item.State, item.Sha256, item.StreamBytes = "written", end.GetSha256(), end.GetStreamBytes()
			return in.SendAndClose(&agentapi.WriteMoveDataResponse{Answer: h.answer()})
		}
		data = append(data, m.GetChunk()...)
	}
}

func (h *fakeHost) VerifyMoveData(in *agentapi.VerifyMoveDataRequest, out agentapi.HostService_VerifyMoveDataServer) error {
	if err := out.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_ReadBytes{ReadBytes: 1}}); err != nil {
		return err
	}
	unlock := h.called("VerifyMoveData")
	item := h.item(in.GetItem())
	answer := refuse("move_state")
	if item != nil && (item.State == "written" || item.State == "verified") {
		sum := sha256.Sum256(h.data[in.GetItem().GetName()])
		if bytes.Equal(sum[:], item.GetSha256()) {
			item.State = "verified"
			answer = h.answer()
		} else {
			item.State = "waiting"
			delete(h.data, in.GetItem().GetName())
			answer = refuse("copy_differs")
		}
	}
	unlock()
	return out.Send(&agentapi.VerifyMoveDataResponse{Part: &agentapi.VerifyMoveDataResponse_Answer{Answer: answer}})
}

func (h *fakeHost) FinishMove(_ context.Context, in *agentapi.FinishMoveRequest) (*agentapi.FinishMoveResponse, error) {
	defer h.called("FinishMove")()
	if h.state.GetMoveId() != in.GetMoveId() || !slices.Contains([]string{"marked", "finishing", "finished"}, h.state.GetState()) ||
		slices.ContainsFunc(h.state.GetItems(), func(i *agentapi.MoveItemState) bool { return i.GetState() != "verified" }) {
		return &agentapi.FinishMoveResponse{Answer: refuse("move_state")}, nil
	}
	if h.halved && h.state.State != "finished" {
		h.halved, h.state.State = false, "finishing"
		return nil, status.Error(codes.Unavailable, "gone")
	}
	h.state.State = "finished"
	return &agentapi.FinishMoveResponse{Answer: h.answer()}, nil
}

func (h *fakeHost) CancelMove(_ context.Context, in *agentapi.CancelMoveRequest) (*agentapi.CancelMoveResponse, error) {
	defer h.called("CancelMove")()
	target := h.state.GetRole() == agentapi.MoveRole_MOVE_ROLE_TARGET
	switch {
	case h.state.GetMoveId() != in.GetMoveId():
		return &agentapi.CancelMoveResponse{Answer: refuse("not_found")}, nil
	case target && (h.state.GetState() == "finishing" || h.state.GetState() == "finished"):
		return &agentapi.CancelMoveResponse{Answer: refuse("move_state")}, nil
	case h.halved && h.state.State != "cancelled":
		h.halved, h.state.State = false, "cancelling"
		return nil, status.Error(codes.Unavailable, "gone")
	}
	if target {
		h.data = map[string][]byte{}
	}
	h.state.State = "cancelled"
	return &agentapi.CancelMoveResponse{Answer: h.answer()}, nil
}

// ---- Brine's side

func (w *world) Client(host string) (agentapi.HostServiceClient, error) {
	if h := w.hosts[host]; h != nil {
		return h.client, nil
	}
	return nil, hosts.ErrNotFound
}

func (w *world) Against(context.Context, Move) ([]Reason, bool) { return w.against, true }

func (w *world) Survey(_ context.Context, m Move, measuring func(*agentapi.MoveItem)) (*agentapi.MoveSurvey, error) {
	if err := w.at("before survey"); err != nil {
		return nil, err
	}
	h := w.hosts[m.From.ID]
	defer h.called("SurveyMove")()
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
	h.mu.Lock()
	defer h.mu.Unlock()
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
	h.mu.Lock()
	h.runs = false
	h.mu.Unlock()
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

func (w *world) Record(_, request string) (*hostdeploy.Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rec := w.requests[request]; rec != nil {
		out := *rec
		return &out, nil
	}
	return nil, hostdeploy.ErrNotFound
}

func (w *world) Settled(ctx context.Context, stack, request string) (*hostdeploy.Record, error) {
	if err := w.at("before settled"); err != nil {
		return nil, err
	}
	return w.Record(stack, request)
}

func (w *world) Target(string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.target, nil
}

func (w *world) SetTarget(_ context.Context, _, host string) error {
	if err := w.at("before target"); err != nil {
		return err
	}
	w.mu.Lock()
	w.target = host
	w.mu.Unlock()
	return w.at("after target")
}

func (w *world) Hold(context.Context, string) (func(), error) { return func() {}, nil }

func (w *world) Tell(m Move, step string, why *Reason) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := step
	if why != nil {
		line += ": " + why.Code
	}
	w.told = append(w.told, line)
}

// open starts Brine, after a kill with what is on disk.
func (w *world) open() {
	w.svc = Open(w.dir, w)
	w.svc.pause = time.Millisecond
	w.svc.mu.Lock()
	for stack := range w.svc.all {
		w.svc.start(stack)
	}
	w.svc.mu.Unlock()
}

// kill ends Brine where it is: nothing is saved from here on.
func (w *world) kill() {
	w.svc.mu.Lock()
	w.svc.dir = os.DevNull
	w.svc.stop()
	w.svc.mu.Unlock()
}

func (w *world) move() Move {
	return Move{Stack: theStack, StackID: "born", From: Host{oldHost, "This host"}, To: Host{newHost, "Attic"}}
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
	if err := w.svc.Start(context.Background(), StartInput{Stack: theStack, Review: r.ID, Confirm: theStack, By: Person{Name: "ada"}}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) reviewed() Review {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if r, ok := w.svc.ReviewOf(theStack, "born"); ok && r.Ready() {
			return r
		}
	}
	w.t.Fatal("the review does not end")
	return Review{}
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
func (w *world) rest() View {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Microsecond) {
		if w.svc.life.Err() != nil {
			w.svc.Stop()
			w.open()
		}
		if v := w.now(); !v.works() {
			w.safe()
			return v
		}
	}
	w.t.Fatalf("the move does not come to rest: %+v after %v", w.now(), w.recent())
	return View{}
}

// tells waits for the outcomes that Brine was told, which come after the record.
func (w *world) tells(want ...string) {
	w.t.Helper()
	var got []string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		w.mu.Lock()
		got = slices.Clone(w.told)
		w.mu.Unlock()
		if slices.Equal(got, want) {
			return
		}
	}
	w.t.Errorf("told %v, not %v", got, want)
}

// honest fails the test unless the page's word is what the hosts have.
func (w *world) honest(v View) {
	w.t.Helper()
	w.safe()
	old, fresh := w.hosts[oldHost], w.hosts[newHost]
	at, _ := w.Target(theStack)
	switch v.State {
	case Done:
		if at != newHost || !fresh.may() || old.may() || !bytes.Equal(fresh.data["notes_db"], old.data["notes_db"]) || !bytes.Equal(fresh.data["data/files"], old.data["data/files"]) {
			w.t.Errorf("not done: target %s, new %v, old %v", at, fresh.state, old.state)
		}
	case Cancelled, Returned:
		if at != oldHost || !old.may() || fresh.may() {
			w.t.Errorf("not %s: target %s, new %v, old %v", v.State, at, fresh.state, old.state)
		}
		if v.State == Cancelled && !v.Left && len(fresh.data) != 0 {
			w.t.Error("the new host still has copies")
		}
	}
	held := w.svc.Held(theStack)
	if v.Active() != errors.Is(held, hostdeploy.ErrStackMoving) {
		w.t.Errorf("%s holds the stack: %v", v.State, held)
	}
}

func TestMoveAndReturn(t *testing.T) {
	w := newWorld(t)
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
	w.hosts[newHost].runs = true
	if err := w.svc.Return(t.Context(), theStack, v.ID, theStack, Person{Name: "ada"}); err != nil {
		t.Fatal(err)
	}
	v = w.rest()
	if v.State != Returned || w.hosts[newHost].runs || !blocks(w.hosts[newHost].state) || len(w.hosts[newHost].data) != 2 {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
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
				h.mu.Lock()
				h.halved = true
				h.mu.Unlock()
			}
			return nil
		},
	}
}

// everywhere runs play once for each fault at each call of a play without one.
func everywhere(t *testing.T, play func(*testing.T, *world) View, want ...string) {
	count := func() int {
		w := newWorld(t)
		play(t, w)
		return w.event
	}()
	if count < 10 {
		t.Fatalf("only %d calls", count)
	}
	for _, kind := range []string{"link", "brine", "agents"} {
		for n := range count {
			t.Run(fmt.Sprintf("%s/%d", kind, n), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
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
		w.hosts[newHost].runs = true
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
	probe := newWorld(t)
	probe.begin()
	probe.rest()
	for n := range probe.event {
		for _, kind := range []string{"", "link", "brine", "agents"} {
			t.Run(fmt.Sprintf("%d%s", n, kind), func(t *testing.T) {
				t.Parallel()
				w := newWorld(t)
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
				if v.State == Cancelled && w.hosts[oldHost].state != nil && w.hosts[oldHost].state.State != "cancelled" {
					t.Error("the old host still has the mark")
				}
				if !w.hosts[oldHost].runs { // a cancel before the down leaves it running
					w.honest(v)
				}
			})
		}
	}
}

func TestCopyThatDiffersWaitsForAPerson(t *testing.T) {
	w := newWorld(t)
	w.hosts[newHost].spoil = 1
	w.begin()
	v := w.rest()
	if v.State != Moving || v.Step != Copy || v.Why == nil || v.Why.Code != "copy_differs" {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
	w.tells(Survey, Check, Down, Mark, "copy: copy_differs")
	if err := w.svc.Continue(theStack, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
}

func TestCopyThatIsAlwaysCutShortWaits(t *testing.T) {
	w := newWorld(t)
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
	if err := w.svc.Continue(theStack, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
}

func TestUnknownDownWaitsForAPerson(t *testing.T) {
	w := newWorld(t)
	w.settle = func(r *hostdeploy.Record) { r.Outcome = hostdeploy.OutcomeUnknown }
	w.begin()
	v := w.rest()
	if v.Step != Down || v.Why == nil || v.Why.Code != "down_unknown" || w.hosts[oldHost].state != nil {
		t.Fatalf("%+v", v)
	}
	// Going on without having settled it asks again and sends nothing.
	if err := w.svc.Continue(theStack, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = w.rest(); v.Why == nil || w.sends != 1 {
		t.Fatalf("%+v, sent %d", v, w.sends)
	}
	w.mu.Lock()
	w.settle = nil
	w.requests[w.last].Acknowledged = true
	w.mu.Unlock()
	if err := w.svc.Continue(theStack, v.ID); err != nil {
		t.Fatal(err)
	}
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
			w := newWorld(t)
			w.open()
			if err := w.svc.StartReview(w.move()); err != nil {
				t.Fatal(err)
			}
			r := w.reviewed()
			change(w)
			if err := w.svc.Start(t.Context(), StartInput{Stack: theStack, Review: r.ID, Confirm: theStack}); err != nil {
				t.Fatal(err)
			}
			v := w.rest()
			if v.State != Refused || v.Why == nil || v.Why.Host == "" || !w.hosts[oldHost].runs || w.svc.Held(theStack) != nil {
				t.Fatalf("%+v", v)
			}
		})
	}
}

func TestStartNeedsAReviewWithoutRefusals(t *testing.T) {
	w := newWorld(t)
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
	if err := w.svc.StartReview(w.move()); err != nil {
		t.Fatal(err)
	}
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
	if err := w.svc.StartReview(w.move()); err != nil {
		t.Fatal(err)
	}
	if err := start(r.ID, theStack); !errors.Is(err, ErrNotReview) {
		t.Errorf("started an older review: %v", err)
	}
	r = w.reviewed()
	if err := start(r.ID, "Notes"); !errors.Is(err, ErrConfirm) {
		t.Errorf("started without the name: %v", err)
	}
	if err := start(r.ID, theStack); err != nil {
		t.Fatal(err)
	}
	if err := w.svc.StartReview(w.move()); !errors.Is(err, ErrActive) && w.now().Active() {
		t.Errorf("a second move was reviewed: %v", err)
	}
	w.rest()
}

// A host takes part in one move at a time, and the later one says which it waits
// for.
func TestTwoMovesTakeTurns(t *testing.T) {
	w := newWorld(t)
	block := make(chan struct{})
	w.fault = func(_ int, event string) error {
		if event == "before "+newHost+" FinishMove" {
			<-block
		}
		return nil
	}
	w.begin()
	other := w.move()
	other.ID, other.Stack, other.State, other.Step, other.Turn = newID(), "wiki", Moving, Switch, time.Now().Add(time.Minute)
	other.From, other.To = Host{newHost, "Attic"}, Host{"host-third", "Shed"}
	w.svc.mu.Lock()
	err := w.svc.put(&other)
	w.svc.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		v, err := w.svc.Get("wiki", "born")
		if err != nil {
			t.Fatal(err)
		}
		if v.Behind == theStack && w.now().Step == Finish {
			break
		}
		if v.Step != Switch || time.Now().After(end) {
			t.Fatalf("the second move did not wait: %+v", v)
		}
	}
	close(block)
	if v := w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if at, _ := w.Target(""); at == "host-third" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the second move never went on")
		}
	}
}

// While the new host cannot be asked, the old one is freed only on a person's
// word, and its copies are deleted once it is back.
func TestCancelWithoutTheNewHost(t *testing.T) {
	w := newWorld(t)
	w.hosts[newHost].spoil = 1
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
	if err := w.svc.Cancel(theStack, v.ID, "", false); err != nil {
		t.Fatal(err)
	}
	for w.now().Trouble == "" {
		time.Sleep(time.Millisecond)
	}
	if w.hosts[oldHost].may() || w.now().State != Cancelling {
		t.Fatal("the old host was freed without the new one's answer")
	}
	if err := w.svc.Cancel(theStack, v.ID, "", true); !errors.Is(err, ErrConfirm) {
		t.Fatalf("went on without the name: %v", err)
	}
	if err := w.svc.Cancel(theStack, v.ID, theStack, true); err != nil {
		t.Fatal(err)
	}
	for w.now().State != Cancelled {
		time.Sleep(time.Millisecond)
	}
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
	w := newWorld(t)
	w.hosts[newHost].spoil = 1
	w.begin()
	v := w.rest()
	saved, err := os.ReadFile(filepath.Join(w.dir, theStack+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Continue(theStack, v.ID); err != nil {
		t.Fatal(err)
	}
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.svc.Stop()
	w.target = oldHost
	if err := os.WriteFile(filepath.Join(w.dir, theStack+".json"), saved, 0o600); err != nil {
		t.Fatal(err)
	}
	w.open()
	if err := w.svc.Cancel(theStack, v.ID, "", false); err != nil {
		t.Fatal(err)
	}
	if v = w.rest(); v.State != Done {
		t.Fatalf("%+v", v)
	}
	w.honest(v)
}

func TestUnmark(t *testing.T) {
	w := newWorld(t)
	w.begin()
	v := w.rest()
	if err := w.svc.Unmark(t.Context(), theStack, newHost, theStack); !errors.Is(err, ErrNoMark) {
		t.Errorf("unmarked the host that runs it: %v", err)
	}
	// The new host is lost, and somebody has set the target back by hand.
	w.target = oldHost
	w.hosts[newHost].data = nil
	if err := w.svc.Unmark(t.Context(), theStack, oldHost, ""); !errors.Is(err, ErrConfirm) {
		t.Errorf("unmarked without the name: %v", err)
	}
	if err := w.svc.Unmark(t.Context(), theStack, oldHost, theStack); err != nil {
		t.Fatal(err)
	}
	if v = w.now(); v.State != Returned || !w.hosts[oldHost].may() {
		t.Fatalf("%+v", v)
	}
}

func TestUnreadableRecordHoldsTheStack(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, theStack+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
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
