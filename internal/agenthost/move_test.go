package agenthost

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

const moveID = "0123456789abcdef0123456789abcdef"

// fakeMover holds one item in memory.
type fakeMover struct {
	data    []byte
	err     error
	hold    bool // Read, write and verify wait until they are cancelled.
	started chan struct{}
	mark    host.MoveMark
	survey  host.MoveSurvey
	source  host.MoveSurvey
	got     []byte
	gotErr  error
	gotEnd  host.MoveDataEnd
	ref     host.MoveRef
	another bool
}

func (f *fakeMover) wait(ctx context.Context) error {
	if f.hold {
		f.started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func (f *fakeMover) state() (host.MoveState, error) {
	item := host.MoveItem{Kind: host.Volume, Name: "app_data"}
	return host.MoveState{ID: moveID, Role: host.MoveTarget, State: "copying", OtherHost: "nas",
		Items: []host.MoveItemState{{Item: item, State: "verified", MoveDataEnd: host.MoveDataEnd{SHA256: []byte("sum"), Bytes: 7}}}}, f.err
}

func (f *fakeMover) SurveyMove(ctx context.Context, _ string, _ host.Recipe, measuring func(host.MoveItem)) (host.MoveSurvey, error) {
	measuring(f.survey.Items[0])
	return f.survey, f.wait(ctx)
}

func (f *fakeMover) CheckMoveTarget(ctx context.Context, _ string, _ host.Recipe, source host.MoveSurvey) (host.MoveTargetCheck, error) {
	f.source = source
	return host.MoveTargetCheck{Host: source.Host}, f.wait(ctx)
}

func (f *fakeMover) MarkMove(_ context.Context, mark host.MoveMark) (host.MoveState, error) {
	f.mark = mark
	return f.state()
}

func (f *fakeMover) MoveStatus(context.Context, string) (host.MoveState, error) { return f.state() }

func (f *fakeMover) ReadMoveData(ctx context.Context, ref host.MoveRef, out io.Writer) (host.MoveDataEnd, error) {
	f.ref = ref
	if _, err := out.Write(f.data); err != nil {
		return host.MoveDataEnd{}, err
	}
	return host.MoveDataEnd{SHA256: []byte("sum"), Bytes: uint64(len(f.data))}, f.wait(ctx)
}

func (f *fakeMover) WriteMoveData(ctx context.Context, ref host.MoveRef, in io.Reader, end func() host.MoveDataEnd) (host.MoveState, error) {
	f.ref = ref
	if err := f.wait(ctx); err != nil {
		return host.MoveState{}, err
	}
	if f.got, f.gotErr = io.ReadAll(in); f.gotErr != nil {
		return host.MoveState{}, &host.Error{Reason: host.ReasonCopyFailed, MoveID: moveID}
	}
	f.gotEnd = end()
	return f.state()
}

func (f *fakeMover) VerifyMoveData(ctx context.Context, _ host.MoveRef, read func(uint64)) (host.MoveState, error) {
	read(42)
	if err := f.wait(ctx); err != nil {
		return host.MoveState{}, err
	}
	return f.state()
}

func (f *fakeMover) FinishMove(context.Context, string, string) (host.MoveState, error) {
	return f.state()
}

func (f *fakeMover) CancelMoveForAnother(context.Context, string, string) (host.MoveState, error) {
	f.another = true
	return f.CancelMove(context.Background(), "", "")
}

func (f *fakeMover) CancelMove(context.Context, string, string) (host.MoveState, error) {
	return f.state()
}

func moving(t *testing.T) (agentapi.HostServiceClient, *fakeMover, *Service) {
	t.Helper()
	c, _, service := connect(t)
	size := uint64(5)
	mover := &fakeMover{started: make(chan struct{}, 8), survey: host.MoveSurvey{
		Host:  host.MoveHost{Engine: host.Podman, Architecture: "amd64", Rootless: true, MaxID: 65536},
		Items: []host.MoveItem{{Kind: host.Volume, Name: "app_data", SizeBytes: &size, External: true, Labels: map[string]string{"a": "b"}, Services: []string{"db"}, Delivered: []string{"x"}}},
	}}
	service.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Mover: mover, Snapshots: t.TempDir()})
	return c, mover, service
}

func itemRef() *agentapi.MoveItemRef {
	return &agentapi.MoveItemRef{Stack: "app", MoveId: moveID, Kind: string(host.Volume), Name: "app_data"}
}

// readAll returns the chunks of a copy, its end or its refusal, and its error.
func readAll(t *testing.T, c agentapi.HostServiceClient) (chunks [][]byte, last *agentapi.ReadMoveDataResponse, err error) {
	t.Helper()
	stream, err := c.ReadMoveData(t.Context(), &agentapi.ReadMoveDataRequest{Item: itemRef()})
	if err != nil {
		t.Fatal(err)
	}
	for {
		in, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return chunks, last, nil
		}
		if err != nil {
			return chunks, last, err
		}
		if chunk := in.GetChunk(); chunk != nil {
			chunks = append(chunks, chunk)
		} else {
			last = in
		}
	}
}

// writeAll sends the messages and returns the answer.
func writeAll(t *testing.T, c agentapi.HostServiceClient, messages ...*agentapi.WriteMoveDataRequest) (*agentapi.WriteMoveDataResponse, error) {
	t.Helper()
	stream, err := c.WriteMoveData(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if err := stream.Send(m); err != nil && !errors.Is(err, io.EOF) {
			t.Fatal(err)
		}
	}
	return stream.CloseAndRecv()
}

func beginCopy() *agentapi.WriteMoveDataRequest {
	return &agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_Begin{Begin: itemRef()}}
}

func copyChunk(data string) *agentapi.WriteMoveDataRequest {
	return &agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_Chunk{Chunk: []byte(data)}}
}

func endCopy() *agentapi.WriteMoveDataRequest {
	return &agentapi.WriteMoveDataRequest{Part: &agentapi.WriteMoveDataRequest_End{End: &agentapi.ReadMoveDataEnd{Sha256: []byte("sum"), StreamBytes: 5}}}
}

func TestMoveNeedsDill(t *testing.T) {
	t.Parallel()
	c, _, service := moving(t)
	service.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Snapshots: t.TempDir()})
	_, err := c.MoveStatus(t.Context(), &agentapi.MoveStatusRequest{Stack: "app"})
	wantReason(t, err, agentapi.ReasonUnsupported)
}

func TestReadMoveDataSendsChunksAndTheHash(t *testing.T) {
	t.Parallel()
	c, mover, _ := moving(t)
	mover.data = bytes.Repeat([]byte("0123456789"), agentapi.MoveChunkBytes/4)
	got, last, err := readAll(t, c)
	if err != nil || last.GetEnd().GetStreamBytes() != uint64(len(mover.data)) || string(last.GetEnd().GetSha256()) != "sum" {
		t.Fatalf("end %v: %v", last, err)
	}
	for _, chunk := range got {
		if len(chunk) > agentapi.MoveChunkBytes {
			t.Errorf("a chunk of %d bytes", len(chunk))
		}
	}
	if !bytes.Equal(bytes.Join(got, nil), mover.data) {
		t.Error("the data changed on its way")
	}
	if want := (host.MoveRef{Stack: "app", ID: moveID, Kind: host.Volume, Name: "app_data"}); mover.ref != want {
		t.Errorf("asked for %v", mover.ref)
	}

	// A failure after some data is a refusal, and never an end.
	mover.err = &host.Error{Reason: host.ReasonCopyFailed, MoveID: moveID}
	_, last, err = readAll(t, c)
	if err != nil || last.GetEnd() != nil || last.GetRefusal().GetReason() != string(host.ReasonCopyFailed) || last.GetRefusal().GetMoveId() != moveID {
		t.Fatalf("after a failure: %v %v", last, err)
	}
}

// A refusal is sent on a stream only while no other message is being sent.
func TestChunksAreBusyWhileTheCallerDoesNotRead(t *testing.T) {
	t.Parallel()
	sending, release := make(chan struct{}), make(chan error)
	out := &chunks{send: func([]byte) error { close(sending); return <-release }}
	if !out.free() {
		t.Fatal("busy before the first write")
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = out.Write([]byte("x")) }()
	<-sending
	if out.free() {
		t.Error("free while a message is being sent")
	}
	release <- nil
	<-done
	if !out.free() {
		t.Error("busy after the write")
	}
	out.send = func([]byte) error { return errors.New("gone") }
	if _, err := out.Write([]byte("x")); err == nil || out.free() {
		t.Error("a broken stream is free")
	}
}

func TestWriteMoveDataNeedsItsEnd(t *testing.T) {
	t.Parallel()
	c, mover, _ := moving(t)
	answer, err := writeAll(t, c, beginCopy(), copyChunk("hel"), copyChunk(""), copyChunk("lo"), endCopy())
	if err != nil || string(mover.got) != "hello" || mover.gotEnd.Bytes != 5 || string(mover.gotEnd.SHA256) != "sum" {
		t.Fatalf("got %q %v: %v", mover.got, mover.gotEnd, err)
	}
	state := answer.GetAnswer().GetState()
	if state.GetMoveId() != moveID || state.GetRole() != agentapi.MoveRole_MOVE_ROLE_TARGET || state.GetOtherHost() != "nas" ||
		len(state.GetItems()) != 1 || state.GetItems()[0].GetState() != "verified" || state.GetItems()[0].GetStreamBytes() != 7 {
		t.Errorf("state %v", state)
	}
	for name, messages := range map[string][]*agentapi.WriteMoveDataRequest{
		"closed before the end": {beginCopy(), copyChunk("hello")},
		"begun twice":           {beginCopy(), beginCopy(), endCopy()},
		"an empty message":      {beginCopy(), {}, endCopy()},
	} {
		mover.gotErr = nil
		answer, err := writeAll(t, c, messages...)
		if err != nil || mover.gotErr == nil || answer.GetAnswer().GetRefusal().GetReason() != string(host.ReasonCopyFailed) {
			t.Errorf("%s: %v %v", name, answer, err)
		}
	}
	_, err = writeAll(t, c, copyChunk("hello"))
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

func TestMoveCallsPassWhatTheyAreGiven(t *testing.T) {
	t.Parallel()
	c, mover, service := moving(t)
	service.deploying.deploy.BindRoot = func(stack string) (string, error) { return "/data/" + stack, nil }
	recipe := &agentapi.DeployRecipe{SnapshotId: mustUpload(t, c, "app", archive(t, [2]string{"main.pkl", "x"})), Entrypoint: "main.pkl"}
	stream, err := c.SurveyMove(t.Context(), &agentapi.SurveyMoveRequest{Stack: "app", Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := stream.Recv()
	survey := answer.GetSurvey()
	if err != nil || len(survey.GetItems()) != 1 {
		t.Fatalf("survey %v: %v", answer, err)
	}
	if _, err := c.CheckMoveTarget(t.Context(), &agentapi.CheckMoveTargetRequest{Stack: "app", Recipe: recipe, Source: survey}); err != nil {
		t.Fatal(err)
	}
	// What the old host said reaches the new one unchanged.
	if mover.source.Host != mover.survey.Host || !proto.Equal(itemMessage(mover.source.Items[0]), itemMessage(mover.survey.Items[0])) {
		t.Errorf("the new host was told %+v", mover.source)
	}
	if _, err := c.MarkMove(t.Context(), &agentapi.MarkMoveRequest{Stack: "app", MoveId: moveID, Role: agentapi.MoveRole_MOVE_ROLE_SOURCE, OtherHost: "nas", Items: survey.GetItems()}); err != nil {
		t.Fatal(err)
	}
	if m := mover.mark; m.Stack != "app" || m.ID != moveID || m.Role != host.MoveSource || m.OtherHost != "nas" || len(m.Items) != 1 || m.BindRoot != "/data/app" {
		t.Errorf("marked %+v", m)
	}
	// An unknown role is passed as none, which Dill refuses.
	if _, err := c.MarkMove(t.Context(), &agentapi.MarkMoveRequest{Stack: "app", MoveId: moveID}); err != nil || mover.mark.Role != "" {
		t.Errorf("no role became %q: %v", mover.mark.Role, err)
	}
	mover.err = &host.Error{Reason: host.ReasonStackMoving, MoveID: moveID}
	refused, err := c.FinishMove(t.Context(), &agentapi.FinishMoveRequest{Stack: "app", MoveId: moveID})
	if err != nil || refused.GetAnswer().GetRefusal().GetReason() != string(host.ReasonStackMoving) {
		t.Errorf("finish: %v %v", refused, err)
	}
	if stream, err = c.SurveyMove(t.Context(), &agentapi.SurveyMoveRequest{Stack: "app"}); err == nil {
		_, err = stream.Recv()
	}
	wantReason(t, err, agentapi.ReasonInvalidArgument)
}

func TestVerifyReportsHowFarItIs(t *testing.T) {
	was := moveReports
	moveReports = time.Millisecond
	t.Cleanup(func() { moveReports = was })
	c, mover, service := moving(t)
	mover.hold = true
	stream, err := c.VerifyMoveData(t.Context(), &agentapi.VerifyMoveDataRequest{Item: itemRef()})
	if err != nil {
		t.Fatal(err)
	}
	if in, err := stream.Recv(); err != nil || in.GetReadBytes() != 42 {
		t.Fatalf("progress %v: %v", in, err)
	}
	if !service.Shutdown(5 * time.Second) {
		t.Fatal("the check did not end")
	}
}

// Stopping the agent ends a copy at once, also when a deploy may finish.
func TestStoppingEndsCopies(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*Service) bool{
		"shutdown": func(s *Service) bool { return s.Shutdown(5 * time.Second) },
		"drain":    func(s *Service) bool { return s.Drain(5*time.Second, t.Logf) },
	} {
		t.Run(name, func(t *testing.T) {
			c, mover, service := moving(t)
			mover.hold = true
			stream, err := c.ReadMoveData(t.Context(), &agentapi.ReadMoveDataRequest{Item: itemRef()})
			if err != nil {
				t.Fatal(err)
			}
			<-mover.started
			if !stop(service) {
				t.Fatal("the copy did not end")
			}
			for err == nil {
				var in *agentapi.ReadMoveDataResponse
				if in, err = stream.Recv(); in.GetEnd() != nil {
					t.Fatal("a cancelled copy has an end")
				}
			}
			_, err = c.MoveStatus(t.Context(), &agentapi.MoveStatusRequest{Stack: "app"})
			wantReason(t, err, agentapi.ReasonBusy)
		})
	}
}

func TestCancelForAnotherStackSaysSo(t *testing.T) {
	t.Parallel()
	c, mover, _ := moving(t)
	for _, another := range []bool{false, true} {
		if _, err := c.CancelMove(t.Context(), &agentapi.CancelMoveRequest{Stack: "app", MoveId: moveID, AnotherStack: another}); err != nil {
			t.Fatal(err)
		}
		if mover.another != another {
			t.Errorf("asked for another stack %t, the host was told %t", another, mover.another)
		}
	}
}

// The caller's own limit on a silent stream is the one Dill keeps.
func TestCancelEndsTheCopiesOfItsMove(t *testing.T) {
	t.Parallel()
	c, mover, _ := moving(t)
	mover.hold = true
	read := make(chan error, 1)
	go func() {
		_, _, err := readAll(t, c)
		read <- err
	}()
	<-mover.started
	if _, err := c.CancelMove(t.Context(), &agentapi.CancelMoveRequest{Stack: "app", MoveId: "fedcba9876543210fedcba9876543210"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-read:
		t.Fatal("the cancel of another move ended the copy:", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err := c.CancelMove(t.Context(), &agentapi.CancelMoveRequest{Stack: "app", MoveId: moveID}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("the copy goes on")
	}
}

func TestMoveStallIsTheSameOnBothSides(t *testing.T) {
	t.Parallel()
	if host.MoveStall != agentapi.MoveStall {
		t.Errorf("Dill gives up after %s, the caller after %s", host.MoveStall, agentapi.MoveStall)
	}
}

func TestHelperImage(t *testing.T) {
	t.Parallel()
	_, _, service := connect(t)
	if image, err := service.HelperImage("brine:v1")(t.Context()); err != nil || image != "brine:v1" {
		t.Errorf("a plain program uses %q: %v", image, err)
	}
	if _, err := service.HelperImage("")(t.Context()); err == nil {
		t.Error("a development build has an image")
	}
	service.Self = containerID
	own, err := service.Engine.InspectContainer(t.Context(), containerID)
	if err != nil {
		t.Fatal(err)
	}
	if image, err := service.HelperImage("brine:v1")(t.Context()); err != nil || image != own.ImageID || image == "" {
		t.Errorf("in a container it uses %q, not %q: %v", image, own.ImageID, err)
	}
}
