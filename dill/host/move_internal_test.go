//go:build linux || darwin

package host

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/datareader"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/takeover"
)

// moveEngine is an engine whose volumes hold one archive each.
type moveEngine struct {
	enginetest.Empty
	kind    string
	volumes map[string]*orchestrator.Stored
	data    map[string][]byte
	stack   []string // the stack's containers
	live    map[string]*orchestrator.LiveConfig
	facts   string
	files   map[string]string // what a survey lists in a volume or folder
	noImage bool
	helpers map[string]string
	hold    chan struct{} // a write ends only when this is closed
	folder  string        // what a volume has, for reading files
	spec    orchestrator.HelperSpec
}

const rootfulFacts = "0 0 4294967295\n\n0 0 4294967295\n\n1000 2000 4096\n"

func newMoveEngine() *moveEngine {
	return &moveEngine{volumes: map[string]*orchestrator.Stored{}, data: map[string][]byte{}, facts: rootfulFacts, files: map[string]string{}, helpers: map[string]string{}}
}

func (e *moveEngine) add(name string, labels map[string]string) {
	e.volumes[name] = &orchestrator.Stored{Name: name, Driver: "local", Labels: labels}
}

func (e *moveEngine) Close() error { return nil }
func (e *moveEngine) Identity(context.Context) (string, string, uint32, error) {
	return "DAEMON-" + e.kind, "", 0, nil
}
func (e *moveEngine) Rootless(context.Context) (bool, error) { return false, nil }
func (e *moveEngine) ImageExists(context.Context, string, string) (bool, error) {
	return !e.noImage, nil
}
func (e *moveEngine) ListStack(context.Context, string) ([]string, error) {
	return slices.Clone(e.stack), nil
}
func (e *moveEngine) ListStackVolumes(_ context.Context, stack string) (names []string, _ error) {
	for name, v := range e.volumes {
		if v.Labels["dill.stack"] == stack {
			names = append(names, name)
		}
	}
	return names, nil
}
func (e *moveEngine) ServiceStatus(context.Context, string) (*orchestrator.ContainerStatus, error) {
	return &orchestrator.ContainerStatus{State: "exited"}, nil
}
func (e *moveEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if live := e.live[name]; live != nil {
		return live, nil
	}
	return &orchestrator.LiveConfig{}, nil
}
func (e *moveEngine) VolumeState(_ context.Context, name string) (*orchestrator.Stored, error) {
	return e.volumes[name], nil
}
func (e *moveEngine) NetworkState(context.Context, string) (*orchestrator.Stored, error) {
	return nil, nil
}
func (e *moveEngine) DeleteNetwork(context.Context, string) error { return nil }
func (e *moveEngine) DeleteVolume(_ context.Context, name string) (string, error) {
	if len(e.helpers) > 0 {
		return "volume is in use", nil
	}
	delete(e.volumes, name)
	delete(e.data, name)
	return "", nil
}
func (e *moveEngine) InspectVolume(_ context.Context, name string) (*orchestrator.VolumeInfo, error) {
	if v := e.volumes[name]; v != nil {
		return &orchestrator.VolumeInfo{Name: name, Driver: v.Driver, Labels: v.Labels}, nil
	}
	return nil, nil
}
func (e *moveEngine) CreateSnapshotMarker(_ context.Context, name string, labels map[string]string) error {
	e.add(name, labels)
	return nil
}
func (e *moveEngine) RemoveSnapshotMarker(_ context.Context, name string) error {
	delete(e.volumes, name)
	return nil
}
func (e *moveEngine) ListSnapshotMarkers(context.Context, string) ([]orchestrator.VolumeInfo, error) {
	return nil, nil
}
func (e *moveEngine) ListHelpers(context.Context) (map[string]string, error) {
	return maps.Clone(e.helpers), nil
}
func (e *moveEngine) RemoveHelper(_ context.Context, name string) error {
	delete(e.helpers, name)
	return nil
}
func (e *moveEngine) CreateMoveVolume(_ context.Context, name string, labels map[string]string) error {
	if e.volumes[name] != nil {
		return orchestrator.ErrVolumeTaken
	}
	e.add(name, labels)
	return nil
}
func (e *moveEngine) ListMoveVolumes(_ context.Context, move string) (names []string, _ error) {
	for name, v := range e.volumes {
		if v.Labels[orchestrator.MoveLabel] == move && v.Labels[orchestrator.MoveMarkLabel] == "" {
			names = append(names, name)
		}
	}
	return names, nil
}

func (e *moveEngine) RunHelper(ctx context.Context, s orchestrator.HelperSpec, stdin io.Reader, stdout io.Writer) error {
	m := s.Mounts[0]
	place := m.Volume + m.Folder
	e.spec = s
	switch {
	case s.Command[0] == "dill":
		var said strings.Builder
		if code := datareader.Main(cmp.Or(m.Folder, e.folder), s.Command[2:], stdout, &said); code != 0 {
			return &orchestrator.HelperError{ExitCode: int64(code), Text: said.String()}
		}
		return nil
	case slices.Equal(s.Command, moveFacts):
		_, err := io.WriteString(stdout, e.facts)
		return err
	case slices.Equal(s.Command, moveMeasure):
		_, err := io.WriteString(stdout, strings.ReplaceAll(e.files[place], "\n", "\x00"))
		return err
	case slices.Equal(s.Command, moveReader):
		for chunk := range slices.Chunk(e.data[place], 700) {
			if _, err := stdout.Write(chunk); err != nil {
				return err
			}
		}
		return nil
	case slices.Equal(s.Command, moveWriter):
		got, err := io.ReadAll(stdin)
		e.data[place] = got
		if e.hold != nil {
			select {
			case <-e.hold:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		if err != nil {
			return err
		}
		if _, err := archiveSum(bytes.NewReader(got)); err != nil {
			return &orchestrator.HelperError{ExitCode: 2, Text: "tar: Unexpected EOF in archive"}
		}
		return nil
	}
	entries, err := os.ReadDir(m.Folder)
	for _, entry := range entries {
		err = errors.Join(err, os.RemoveAll(filepath.Join(m.Folder, entry.Name())))
	}
	return err
}

// moveHost is a host with its engine and the folder of the stack "app".
type moveHost struct {
	*Host
	engine *moveEngine
	bind   string
}

func newMoveHost(t *testing.T, kind string) *moveHost {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	state, err := coordination.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	e := newMoveEngine()
	e.kind = kind
	bind, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &moveHost{engine: e, bind: bind, Host: &Host{kind: Docker, state: state, stateDir: dir,
		engines:   func(context.Context) (orchestrator.Engine, error) { return e, nil },
		moveImage: func(context.Context) (string, error) { return "brine", nil }}}
}

const testMove = "0123456789abcdef0123456789abcdef"

func (h *moveHost) mark(t *testing.T, role MoveRole, items ...MoveItem) {
	t.Helper()
	if _, err := h.MarkMove(t.Context(), MoveMark{Stack: "app", ID: testMove, Role: role, OtherHost: "nas", Items: items, BindRoot: h.bind}); err != nil {
		t.Fatal(err, reasonText(err))
	}
}

func reasonText(err error) string {
	if failure, ok := errors.AsType[*Error](err); ok {
		return string(failure.Reason) + ": " + failure.Detail
	}
	return fmt.Sprint(err)
}

func wantReason(t *testing.T, what string, err error, want Reason) {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) || failure.Reason != want {
		t.Fatalf("%s: want %s, got %s", what, want, reasonText(err))
	}
}

func refTo(item MoveItem) MoveRef {
	return MoveRef{Stack: "app", ID: testMove, Kind: item.Kind, Name: item.Name}
}

// movePair is an old host that has the volume app_data, both marked.
func movePair(t *testing.T) (old, target *moveHost, item MoveItem) {
	old, target = newMoveHost(t, "old"), newMoveHost(t, "new")
	item = MoveItem{Kind: Volume, Name: "app_data", Labels: map[string]string{"kind": "db"}}
	old.engine.add(item.Name, map[string]string{"dill.managed": "true", "dill.stack": "app"})
	old.engine.data[item.Name] = moveArchive(t, nil)
	old.mark(t, MoveSource, item)
	target.mark(t, MoveTarget, item)
	return old, target, item
}

func send(t *testing.T, old, target *moveHost, item MoveItem, change func([]byte) []byte) error {
	t.Helper()
	var archive bytes.Buffer
	end, err := old.ReadMoveData(t.Context(), refTo(item), &archive)
	if err != nil {
		t.Fatal(reasonText(err))
	}
	sent := archive.Bytes()
	if change != nil {
		sent = change(bytes.Clone(sent))
	}
	_, err = target.WriteMoveData(t.Context(), refTo(item), bytes.NewReader(sent), func() MoveDataEnd { return end })
	return err
}

func TestCopyAgainRemovesTheHelperThatWasLeft(t *testing.T) {
	t.Parallel()
	old, target, item := movePair(t)
	if send(t, old, target, item, func(archive []byte) []byte { return archive[:len(archive)/2] }) == nil {
		t.Fatal("half an archive was taken")
	}
	if err := send(t, old, target, item, nil); err != nil {
		t.Fatal(reasonText(err))
	}
	target.engine.helpers = map[string]string{helperName("app"): "app"}
	if err := send(t, old, target, item, nil); err != nil {
		t.Fatal(reasonText(err))
	}
}

func TestMoveCopiesAndFinishes(t *testing.T) {
	t.Parallel()
	old, target, item := movePair(t)
	_, err := target.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "finish without a copy", err, ReasonMoveState)
	_, err = target.VerifyMoveData(t.Context(), refTo(item), nil)
	wantReason(t, "verify without a copy", err, ReasonMoveState)
	if err := send(t, old, target, item, nil); err != nil {
		t.Fatal(reasonText(err))
	}
	want := map[string]string{"dill.managed": "true", "dill.stack": "app", "kind": "db", orchestrator.MoveLabel: testMove}
	if got := target.engine.volumes[item.Name].Labels; !maps.Equal(got, want) {
		t.Fatalf("labels %v", got)
	}
	_, err = target.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "finish without a check", err, ReasonMoveState)
	var read uint64
	state, err := target.VerifyMoveData(t.Context(), refTo(item), func(n uint64) { read = n })
	if err != nil || state.Items[0].State != MoveVerified || read != state.Items[0].Bytes {
		t.Fatalf("%+v %d %v", state, read, err)
	}
	wantReason(t, "write again", send(t, old, target, item, nil), ReasonMoveState)
	_, err = old.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "finish on the old host", err, ReasonMoveState)
	for range 2 {
		if state, err = target.FinishMove(t.Context(), "app", testMove); err != nil || state.State != MoveFinished {
			t.Fatalf("%+v %v", state, err)
		}
	}
	if target.engine.volumes[orchestrator.MoveMarkName("app")] != nil || old.engine.volumes[orchestrator.MoveMarkName("app")] == nil {
		t.Fatal("the new host's mark goes and the old one's stays")
	}
	_, err = target.CancelMove(t.Context(), "app", testMove)
	wantReason(t, "cancel after the end", err, ReasonMoveState)
	if err := target.notMoving(t.Context(), target.engine, engineIDOf(t, target), "app"); err != nil {
		t.Fatal(err)
	}
	wantReason(t, "the old host", old.notMoving(t.Context(), old.engine, engineIDOf(t, old), "app"), ReasonStackMoving)
}

func engineIDOf(t *testing.T, h *moveHost) string {
	t.Helper()
	id, err := h.identify(t.Context(), h.engine)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMoveDamagedCopyIsDeleted(t *testing.T) {
	t.Parallel()
	old, target, item := movePair(t)
	none := func(what string) {
		t.Helper()
		if target.engine.volumes[item.Name] != nil {
			t.Fatalf("%s: the volume is left", what)
		}
		state, err := target.MoveStatus(t.Context(), "app")
		if err != nil || state.Items[0].State != MoveWaiting {
			t.Fatalf("%s: %+v %v", what, state, err)
		}
	}
	// A cut that leaves whole files is caught by the end of the archive, and one
	// that leaves out only padding by its length.
	for what, change := range map[string]func([]byte) []byte{
		"cut":         func(b []byte) []byte { return b[:len(b)/2] },
		"without end": func(b []byte) []byte { return b[:len(b)-1024] },
		"padded":      func(b []byte) []byte { return append(b, make([]byte, 512)...) },
		"nothing":     func([]byte) []byte { return nil },
	} {
		wantReason(t, what, send(t, old, target, item, change), ReasonCopyFailed)
		none(what)
	}
	if err := send(t, old, target, item, func(b []byte) []byte {
		b[bytes.Index(b, []byte("content"))] ^= 1
		return b
	}); err != nil {
		t.Fatal(reasonText(err))
	}
	_, err := target.VerifyMoveData(t.Context(), refTo(item), nil)
	wantReason(t, "changed", err, ReasonCopyDiffers)
	none("changed")
	_, err = target.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "finish", err, ReasonMoveState)
}

// What a take-over kept on the old host is not listed for a stack that may be
// another of the same name, and goes off the record when the mark is ended for
// one. A cancel of the moved stack's own move brings the list back.
func TestKeptContainersOfAMovedStack(t *testing.T) {
	t.Parallel()
	for name, another := range map[string]bool{"the same stack": false, "another stack": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newMoveHost(t, "old")
			engineID := engineIDOf(t, h)
			kept := orchestrator.TakenName("web")
			h.engine.live = map[string]*orchestrator.LiveConfig{kept: {ID: "old-web"}}
			if err := takeover.Write(h.stateDir, takeover.Record{Version: 1, Engine: engineID, Stack: "app",
				Kept: []dag.Taken{{ID: "old-web", Name: "web", Service: "web"}}}); err != nil {
				t.Fatal(err)
			}
			list := func(want int) {
				t.Helper()
				got, err := h.KeptContainers(t.Context(), "app")
				if err != nil || len(got) != want {
					t.Fatalf("kept %v %s, want %d", got, reasonText(err), want)
				}
			}
			list(1)
			h.mark(t, MoveSource)
			list(0)
			if removed, err := h.RemoveKept(t.Context(), "app", []string{"old-web"}); err != nil || len(removed) != 0 {
				t.Fatalf("removed %v of a moved stack: %s", removed, reasonText(err))
			}
			cancel, want := h.CancelMove, 1
			if another {
				cancel, want = h.CancelMoveForAnother, 0
			}
			if _, err := cancel(t.Context(), "app", testMove); err != nil {
				t.Fatal(reasonText(err))
			}
			list(want)
		})
	}
}

// A volume that the move did not make is neither written nor deleted.
func TestMoveKeepsWhatIsThere(t *testing.T) {
	t.Parallel()
	old, target, item := movePair(t)
	target.engine.add(item.Name, map[string]string{"dill.stack": "app"})
	target.engine.data[item.Name] = []byte("precious")
	wantReason(t, "write", send(t, old, target, item, nil), ReasonMoveState)
	if _, err := target.CancelMove(t.Context(), "app", testMove); err != nil {
		t.Fatal(reasonText(err))
	}
	if _, err := old.CancelMove(t.Context(), "app", testMove); err != nil {
		t.Fatal(reasonText(err))
	}
	if string(target.engine.data[item.Name]) != "precious" || old.engine.volumes[item.Name] == nil {
		t.Fatal("a cancel deleted a volume that the move did not make")
	}
	for _, h := range []*moveHost{old, target} {
		if err := h.notMoving(t.Context(), h.engine, engineIDOf(t, h), "app"); err != nil {
			t.Fatal(reasonText(err))
		}
	}
	_, err := old.MarkMove(t.Context(), MoveMark{Stack: "app", ID: testMove, Role: MoveSource})
	wantReason(t, "mark a cancelled move", err, ReasonMoveState)
}

func TestMoveMark(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "old")
	item := MoveItem{Kind: Volume, Name: "app_data"}
	mark := MoveMark{Stack: "app", ID: testMove, Role: MoveSource, OtherHost: "nas", Items: []MoveItem{item}, BindRoot: h.bind}
	_, err := h.MoveStatus(t.Context(), "app")
	wantReason(t, "status without a move", err, ReasonNotFound)
	for what, change := range map[string]func(*MoveMark){
		"id":           func(m *MoveMark) { m.ID = "../x" },
		"role":         func(m *MoveMark) { m.Role = "" },
		"kind":         func(m *MoveMark) { m.Items = []MoveItem{{Kind: Container, Name: "x"}} },
		"volume path":  func(m *MoveMark) { m.Items = []MoveItem{{Kind: Volume, Name: "/etc"}} },
		"folder up":    func(m *MoveMark) { m.Items = []MoveItem{{Kind: Folder, Name: "../x"}} },
		"whole folder": func(m *MoveMark) { m.Items = []MoveItem{{Kind: Folder, Name: "."}} },
		"overlap":      func(m *MoveMark) { m.Items = []MoveItem{{Kind: Folder, Name: "a"}, {Kind: Folder, Name: "a/b"}} },
		"twice":        func(m *MoveMark) { m.Items = []MoveItem{item, item} },
		"label":        func(m *MoveMark) { m.Items[0].Labels = map[string]string{"dill.stack": "other"} },
		"delivered":    func(m *MoveMark) { m.Items = []MoveItem{{Kind: Folder, Name: "a", Delivered: []string{"../b"}}} },
	} {
		bad := mark
		bad.Items = []MoveItem{item}
		change(&bad)
		_, err := h.MarkMove(t.Context(), bad)
		wantReason(t, what, err, ReasonInvalidRequest)
	}
	h.engine.stack = []string{"app-web"}
	_, err = h.MarkMove(t.Context(), mark)
	wantReason(t, "with containers", err, ReasonMoveState)
	h.engine.stack = nil
	for range 2 {
		h.mark(t, MoveSource, item)
	}
	other := mark
	other.ID = strings.Repeat("f", 32)
	_, err = h.MarkMove(t.Context(), other)
	wantReason(t, "another move", err, ReasonStackMoving)
	var failure *Error
	if errors.As(err, &failure); failure.MoveID != testMove || !strings.Contains(failure.Detail, "nas") {
		t.Fatalf("%+v", failure)
	}
	changed := mark
	changed.Items = nil
	_, err = h.MarkMove(t.Context(), changed)
	wantReason(t, "other items", err, ReasonMoveState)
	_, err = h.CancelMove(t.Context(), "app", other.ID)
	wantReason(t, "cancel another move", err, ReasonStackMoving)

	// Either of the two is enough to stop a start, and to cancel.
	name := orchestrator.MoveMarkName("app")
	delete(h.engine.volumes, name)
	id := engineIDOf(t, h)
	wantReason(t, "without the mark", h.notMoving(t.Context(), h.engine, id, "app"), ReasonStackMoving)
	h.mark(t, MoveSource, item)
	if h.engine.volumes[name] == nil {
		t.Fatal("marking again leaves the mark again")
	}
	if err := h.state.WriteMove(id, "app", []byte("{")); err != nil {
		t.Fatal(err)
	}
	wantReason(t, "a broken record", h.notMoving(t.Context(), h.engine, id, "app"), ReasonStateUnavailable)
	fresh := newMoveHost(t, "old")
	fresh.engine = h.engine
	fresh.engines = h.engines
	if err := fresh.notMoving(t.Context(), h.engine, id, "app"); !errors.Is(err, orchestrator.ErrStackMoving) {
		t.Fatal("without the record: ", err)
	}
	state, err := fresh.MoveStatus(t.Context(), "app")
	if err != nil || state.ID != testMove || state.Role != MoveSource || state.State != MoveMarked {
		t.Fatalf("%+v %v", state, err)
	}
	if _, err := fresh.CancelMove(t.Context(), "app", testMove); err != nil || h.engine.volumes[name] != nil {
		t.Fatal(reasonText(err))
	}
}

// A caller may hand its options to another process as JSON.
func TestMoveImageIsNotInTheOptionsJSON(t *testing.T) {
	t.Parallel()
	if _, err := json.Marshal(Options{MoveImage: func(context.Context) (string, error) { return "", nil }}); err != nil {
		t.Fatal(err)
	}
}

// A host that knows nothing of the move refuses each call, and stays up.
func TestMoveCallsWithoutARecord(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "new")
	ref := refTo(MoveItem{Kind: Volume, Name: "app_data"})
	for name, call := range map[string]func() error{
		"status": func() error { _, err := h.MoveStatus(t.Context(), "app"); return err },
		"finish": func() error { _, err := h.FinishMove(t.Context(), "app", testMove); return err },
		"cancel": func() error { _, err := h.CancelMove(t.Context(), "app", testMove); return err },
		"verify": func() error { _, err := h.VerifyMoveData(t.Context(), ref, nil); return err },
		"read":   func() error { _, err := h.ReadMoveData(t.Context(), ref, io.Discard); return err },
		"write": func() error {
			_, err := h.WriteMoveData(t.Context(), ref, bytes.NewReader(nil), func() MoveDataEnd { return MoveDataEnd{} })
			return err
		},
	} {
		wantReason(t, name, call(), ReasonNotFound)
	}
}

// A new host that lost its record cannot say that everything was copied.
// The volumes of a finished move are the stack's data: its ID cannot come back
// and take them along in a cancel, not even when the record is gone.
func TestMoveIDIsNotUsedAgainOverItsVolumes(t *testing.T) {
	t.Parallel()
	target := newMoveHost(t, "new")
	target.engine.add("app_data", map[string]string{orchestrator.MoveLabel: testMove, "dill.stack": "app"})
	mark := MoveMark{Stack: "app", ID: testMove, Role: MoveTarget, BindRoot: target.bind, Items: []MoveItem{{Kind: Volume, Name: "app_data"}}}
	_, err := target.MarkMove(t.Context(), mark)
	wantReason(t, "mark with a used ID", err, ReasonMoveState)
	_, err = target.CancelMove(t.Context(), "app", testMove)
	wantReason(t, "cancel", err, ReasonNotFound)
	if target.engine.volumes["app_data"] == nil {
		t.Fatal("the data was deleted")
	}
}

func TestMoveFinishNeedsTheRecord(t *testing.T) {
	t.Parallel()
	_, target, _ := movePair(t)
	fresh := newMoveHost(t, "new")
	fresh.engine, fresh.engines = target.engine, target.engines
	_, err := fresh.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "finish", err, ReasonMoveState)
	if target.engine.volumes[orchestrator.MoveMarkName("app")] == nil {
		t.Fatal("the mark is gone")
	}
}

func TestMoveStalls(t *testing.T) {
	was := moveStall
	moveStall = 50 * time.Millisecond
	t.Cleanup(func() { moveStall = was })
	old, target, item := movePair(t)
	blocked := make(chan struct{})
	t.Cleanup(func() { close(blocked) })
	_, err := old.ReadMoveData(t.Context(), refTo(item), writerFunc(func([]byte) (int, error) { <-blocked; return 0, io.ErrClosedPipe }))
	wantReason(t, "a reader nobody listens to", err, ReasonCopyFailed)
	target.engine.hold = make(chan struct{})
	wantReason(t, "a writer that hangs", send(t, old, target, item, nil), ReasonCopyFailed)
	if target.engine.volumes[item.Name] != nil {
		t.Fatal("the volume is left")
	}
}

func TestMoveCopiesOneAtATime(t *testing.T) {
	t.Parallel()
	old, _, item := movePair(t)
	_, err := old.ReadMoveData(t.Context(), refTo(item), writerFunc(func(p []byte) (int, error) {
		_, err := old.ReadMoveData(t.Context(), refTo(item), io.Discard)
		wantReason(t, "a second copy", err, ReasonStackBusy)
		_, err = old.CancelMove(t.Context(), "app", testMove)
		wantReason(t, "a cancel meanwhile", err, ReasonStackBusy)
		return len(p), nil
	}))
	if err != nil {
		t.Fatal(reasonText(err))
	}
	old.engine.volumes[item.Name].Users = []orchestrator.StoredUser{{Name: "someone"}}
	_, err = old.ReadMoveData(t.Context(), refTo(item), io.Discard)
	wantReason(t, "a volume in use", err, ReasonCopyFailed)
}

// What is written of a folder stays beside its place until the move finishes.
func TestMoveFolder(t *testing.T) {
	t.Parallel()
	old, target := newMoveHost(t, "old"), newMoveHost(t, "new")
	item := MoveItem{Kind: Folder, Name: "conf/app", Delivered: []string{"main.conf"}}
	for _, name := range []string{"main.conf", "written"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(old.bind, "conf/app"), 0o755), os.WriteFile(filepath.Join(old.bind, "conf/app", name), []byte(name), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	_, err := old.MarkMove(t.Context(), MoveMark{Stack: "app", ID: testMove, Role: MoveSource, Items: []MoveItem{item}, BindRoot: old.bind})
	wantReason(t, "a file Dill did not deliver", err, ReasonMoveState)
	root, err := os.OpenRoot(old.bind)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	sum, err := old.hashFile(root, "app", "conf/app/main.conf")
	if err != nil {
		t.Fatal(err)
	}
	if err := old.writeLedger(bindLedger{Version: 1, Stack: "app", Files: map[string]bindEntry{"conf/app/main.conf": {Sum: sum}}}); err != nil {
		t.Fatal(err)
	}
	old.mark(t, MoveSource, item)
	target.mark(t, MoveTarget, item)
	old.engine.data[filepath.Join(old.bind, "conf/app")] = moveArchive(t, nil)
	if err := send(t, old, target, item, nil); err != nil {
		t.Fatal(reasonText(err))
	}
	if _, err := os.Stat(filepath.Join(target.bind, "conf/app")); err == nil {
		t.Fatal("the folder is in place before it was checked")
	}
	staged := filepath.Join(target.bind, "conf", ".dill-move-"+testMove+"-0")
	if err := os.WriteFile(filepath.Join(staged, "main.conf"), []byte("main.conf"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := target.VerifyMoveData(t.Context(), refTo(item), nil); err != nil {
		t.Fatal(reasonText(err))
	}
	if err := errors.Join(os.Mkdir(filepath.Join(target.bind, "conf/app"), 0o755), os.WriteFile(filepath.Join(target.bind, "conf/app/mine"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	_, err = target.FinishMove(t.Context(), "app", testMove)
	wantReason(t, "a folder that is taken", err, ReasonMoveState)
	wantReason(t, "still marked", target.notMoving(t.Context(), target.engine, engineIDOf(t, target), "app"), ReasonStackMoving)
	if err := os.Remove(filepath.Join(target.bind, "conf/app/mine")); err != nil {
		t.Fatal(err)
	}
	if _, err := target.FinishMove(t.Context(), "app", testMove); err != nil {
		t.Fatal(reasonText(err))
	}
	if got, err := target.delivered("app", target.bind, "conf/app"); err != nil || !slices.Equal(got, item.Delivered) {
		t.Fatal(got, err)
	}
	if _, err := os.Stat(staged); err == nil {
		t.Fatal("the staged folder is left")
	}
}

func TestMoveCancelDeletesStagedFolders(t *testing.T) {
	t.Parallel()
	target := newMoveHost(t, "new")
	item := MoveItem{Kind: Folder, Name: "data"}
	target.mark(t, MoveTarget, item)
	archive := moveArchive(t, nil)
	sum, err := archiveSum(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.WriteMoveData(t.Context(), refTo(item), bytes.NewReader(archive), func() MoveDataEnd { return MoveDataEnd{SHA256: sum, Bytes: uint64(len(archive))} }); err != nil {
		t.Fatal(reasonText(err))
	}
	staged := filepath.Join(target.bind, ".dill-move-"+testMove+"-0")
	if err := os.WriteFile(filepath.Join(staged, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := target.CancelMove(t.Context(), "app", testMove); err != nil {
		t.Fatal(reasonText(err))
	}
	if left, err := os.ReadDir(target.bind); err != nil || len(left) > 0 {
		t.Fatal(left, err)
	}
}

// surveyed runs the old host's survey of a configuration.
func surveyed(t *testing.T, h *moveHost, cfg *config.DillConfig) MoveSurvey {
	t.Helper()
	c, err := h.openMove(t.Context(), "app", false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	s := &surveying{moveCall: c, ev: &evaluated{cfg: cfg, stack: "app", root: t.TempDir(), bindRoot: h.bind}}
	if err := s.source(t.Context()); err != nil {
		t.Fatal(reasonText(err))
	}
	return s.MoveSurvey
}

func reasonCodes(reasons []MoveReason) string {
	var out []string
	for _, r := range reasons {
		code := r.Code
		if r.Warning {
			code = "(" + code + ")"
		}
		out = append(out, code)
	}
	return strings.Join(out, " ")
}

func mounting(volumes ...config.VolumeMount) *config.Service {
	s := &config.Service{Image: "app", DeclaredVolumes: map[string]config.VolumeDeclaration{}}
	for _, v := range volumes {
		s.Mounts = append(s.Mounts, rawMount(v))
		if v.Type == "volume" {
			d := config.VolumeDeclaration{Ownership: config.VolumeManaged}
			if v.External {
				d = config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: v.Source}
			}
			s.DeclaredVolumes[v.Source] = d
		}
	}
	return s
}

func rawMount(v config.VolumeMount) json.RawMessage {
	if v.Type == "bind" {
		return json.RawMessage(fmt.Sprintf(`{"type":"bind","source":%q,"target":%q}`, v.Source, v.Target))
	}
	return json.RawMessage(fmt.Sprintf(`{"type":"volume","volume":%q,"target":%q}`, v.Source, v.Target))
}

const oneFile = "0 0 d 8 2 41 \n999 999 f 16 2 41 a\n999 999 f 16 2 41 b\n70 1001 f 8 1 41 c\n"

func TestMoveSurvey(t *testing.T) {
	t.Parallel()
	data := config.VolumeMount{Type: "volume", Source: "data", Target: "/data"}
	external := config.VolumeMount{Type: "volume", Source: "media", Target: "/media", External: true}
	for name, tc := range map[string]struct {
		volumes []config.VolumeMount
		change  func(*testing.T, *moveHost)
		want    string
		items   int
	}{
		"nothing yet":      {volumes: []config.VolumeMount{data}},
		"a volume":         {volumes: []config.VolumeMount{data}, change: func(_ *testing.T, h *moveHost) { h.engine.add("app_data", nil) }, items: 1},
		"external missing": {volumes: []config.VolumeMount{external}, want: MoveVolumeMissing},
		"driver": {volumes: []config.VolumeMount{data}, want: MoveVolumeDriver, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_data", nil)
			h.engine.volumes["app_data"].Options = map[string]string{"type": "nfs"}
		}},
		"shared": {volumes: []config.VolumeMount{external}, want: MoveVolumeInUse, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("media", nil)
			h.engine.volumes["media"].Users = []orchestrator.StoredUser{{Name: "player"}}
		}},
		"used by the stack": {volumes: []config.VolumeMount{data}, items: 1, change: func(_ *testing.T, h *moveHost) {
			h.engine.stack = []string{"app-web"}
			h.engine.add("app_data", nil)
			h.engine.volumes["app_data"].Users = []orchestrator.StoredUser{{Name: "app-web"}}
		}},
		"device": {volumes: []config.VolumeMount{data}, items: 1, want: MoveSpecialFiles, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_data", nil)
			h.engine.files["app_data"] = oneFile + "0 0 c 0 1 41 null\n"
		}},
		"nested": {volumes: []config.VolumeMount{data}, items: 1, want: MoveNestedMount, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_data", nil)
			h.engine.files["app_data"] = oneFile + "0 0 d 0 2 42 mounted\n"
		}},
		"unreadable": {volumes: []config.VolumeMount{data}, items: 1, want: MoveUnreadable, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_data", nil)
			h.engine.files["app_data"] = "cut"
		}},
		"no image": {volumes: []config.VolumeMount{data}, items: 1, want: MoveHelperImage, change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_data", nil)
			h.engine.noImage = true
		}},
		"anonymous": {want: MoveAnonymousVolume, change: func(_ *testing.T, h *moveHost) {
			h.engine.stack = []string{"app-web"}
			h.engine.live = map[string]*orchestrator.LiveConfig{"app-web": {AnonymousVolumes: []config.VolumeMount{{Type: "volume", Source: "full", Target: "/db"}, {Type: "volume", Source: "empty", Target: "/x"}}}}
			h.engine.files["full"], h.engine.files["empty"] = oneFile, "0 0 d 8 2 41 \n"
		}},
		"set aside": {want: string(ReasonUpdateInterrupted), change: func(_ *testing.T, h *moveHost) { h.engine.stack = []string{"app-web.dill-previous"} }},
		"moving":    {want: string(ReasonStackMoving), change: func(t *testing.T, h *moveHost) { h.mark(t, MoveSource) }},
		"no longer named": {want: "(" + MoveVolumeNotNamed + ")", change: func(_ *testing.T, h *moveHost) {
			h.engine.add("app_old", map[string]string{"dill.stack": "app"})
		}},
		"outside": {volumes: []config.VolumeMount{{Type: "bind", Source: "/srv/media", Target: "/m"}, {Type: "bind", Source: "/etc/localtime", Target: "/etc/localtime"}}, want: "(" + MoveAbsoluteFolder + ")"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMoveHost(t, "old")
			h.engine.files["app_data"], h.engine.files["media"] = oneFile, oneFile
			if tc.change != nil {
				tc.change(t, h)
			}
			got := surveyed(t, h, &config.DillConfig{Services: map[string]*config.Service{"web": mounting(tc.volumes...)}})
			if reasonCodes(got.Reasons) != tc.want || len(got.Items) != tc.items {
				t.Fatalf("%q, items %+v", reasonCodes(got.Reasons), got.Items)
			}
			if tc.want == "" && tc.items == 1 {
				// Two names of one file count once.
				if i := got.Items[0]; *i.SizeBytes != 32*512 || *i.Files != 3 || *i.MaxID != 1001 || !slices.Equal(i.Services, []string{"web"}) {
					t.Fatalf("%d bytes, %d files, ID %d, %v", *i.SizeBytes, *i.Files, *i.MaxID, i.Services)
				}
			}
			if got.Host.MaxID != 4294967294 && tc.want != MoveHelperImage {
				t.Fatalf("%+v", got.Host)
			}
		})
	}
}

func TestMoveSurveyFolders(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "old")
	bind := func(rel string) config.VolumeMount {
		return config.VolumeMount{Type: "bind", Source: filepath.Join(h.bind, rel), Target: "/" + rel}
	}
	for _, dir := range []string{"data/inner", "other"} {
		if err := os.MkdirAll(filepath.Join(h.bind, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		h.engine.files[filepath.Join(h.bind, strings.TrimSuffix(dir, "/inner"))] = oneFile
	}
	if err := errors.Join(os.WriteFile(filepath.Join(h.bind, "single.db"), nil, 0o600), os.Symlink("data", filepath.Join(h.bind, "link"))); err != nil {
		t.Fatal(err)
	}
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": mounting(bind("data"), bind("data/inner"), bind("missing"), bind("single.db"), bind("link"))}}
	got := surveyed(t, h, cfg)
	if want := MoveUnreadable + " " + MoveFileNotCopied; reasonCodes(got.Reasons) != want || len(got.Items) != 1 || got.Items[0].Name != "data" {
		t.Fatalf("%s %+v", reasonCodes(got.Reasons), got.Items)
	}
	got = surveyed(t, h, &config.DillConfig{Services: map[string]*config.Service{"web": mounting(config.VolumeMount{Type: "bind", Source: h.bind, Target: "/all"})}})
	if reasonCodes(got.Reasons) != MoveWholeFolder {
		t.Fatal(reasonCodes(got.Reasons))
	}
}

func TestMoveSurveyWarnings(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "old")
	h.engine.add("app_backups", map[string]string{"dill.stack": "app"})
	web := mounting()
	web.Snapshot = &config.Snapshot{Image: "tool", Save: []string{"dump"}, DeclaredVolumes: map[string]config.VolumeDeclaration{"backups": {Ownership: config.VolumeManaged}},
		Mounts: []json.RawMessage{rawMount(config.VolumeMount{Type: "volume", Source: "backups", Target: "/b"})}}
	got := surveyed(t, h, &config.DillConfig{Networks: []config.NetworkDeclaration{{Name: "lan", Driver: "macvlan"}}, Services: map[string]*config.Service{"web": web}})
	if want := "(" + MoveFixedNetwork + ") (" + MoveSnapshotsStay + ")"; reasonCodes(got.Reasons) != want || len(got.Items) != 0 {
		t.Fatalf("%s %+v", reasonCodes(got.Reasons), got.Items)
	}
}

func TestMoveTargetReasons(t *testing.T) {
	t.Parallel()
	size, id := uint64(3<<20), uint32(100999)
	item := MoveItem{Kind: Volume, Name: "app_data", SizeBytes: &size, MaxID: &id}
	folder := MoveItem{Kind: Folder, Name: "data", SizeBytes: &size, MaxID: &id}
	fine := MoveHost{Engine: Docker}
	for name, tc := range map[string]struct {
		change func(*testing.T, *moveHost, *MoveSurvey)
		want   string
	}{
		"other engine":       {change: func(_ *testing.T, _ *moveHost, s *MoveSurvey) { s.Host.Engine = Podman }, want: MoveEngineKind},
		"other architecture": {change: func(_ *testing.T, _ *moveHost, s *MoveSurvey) { s.Host.Architecture = "vax" }, want: MoveArchitecture},
		"stack there":        {change: func(_ *testing.T, h *moveHost, _ *MoveSurvey) { h.engine.stack = []string{"app-web"} }, want: MoveStackExists},
		"volume there":       {change: func(_ *testing.T, h *moveHost, _ *MoveSurvey) { h.engine.add("app_data", nil) }, want: MoveVolumeExists},
		"folder there": {change: func(t *testing.T, h *moveHost, _ *MoveSurvey) {
			if err := os.MkdirAll(filepath.Join(h.bind, "data/x"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: MoveFolderExists},
		"IDs": {change: func(_ *testing.T, h *moveHost, _ *MoveSurvey) {
			h.engine.facts = "0 1000 1\n1 100000 65536\n\n0 1000 1\n1 100000 65536\n\n100000 200000 4096\n"
		}, want: MoveIDRange + " " + MoveIDRange},
		"space": {change: func(_ *testing.T, h *moveHost, _ *MoveSurvey) {
			h.engine.facts = strings.Replace(rootfulFacts, "1000 2000 4096", "700 2000 4096", 1)
		}, want: MoveDiskSpace},
		"unknown facts": {change: func(_ *testing.T, h *moveHost, _ *MoveSurvey) { h.engine.facts = "" }, want: string(ReasonCopyFailed)},
		"unknown size":  {change: func(_ *testing.T, _ *moveHost, s *MoveSurvey) { s.Items[0].SizeBytes = nil }, want: MoveUnreadable},
		"nothing":       {change: func(*testing.T, *moveHost, *MoveSurvey) {}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMoveHost(t, "new")
			source := MoveSurvey{Host: fine, Items: []MoveItem{item, folder}}
			c, err := h.openMove(t.Context(), "app", false, true)
			if err != nil {
				t.Fatal(err)
			}
			defer c.close()
			host, _, err := (&surveying{moveCall: c}).facts(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			source.Host.Architecture = host.Architecture
			tc.change(t, h, &source)
			s := &surveying{moveCall: c, ev: &evaluated{stack: "app", bindRoot: h.bind}}
			// The recipe is not one that can be evaluated: a reason, and no plan.
			plan, err := s.target(t.Context(), Recipe{BindRoot: h.bind}, source)
			if err != nil || plan != nil {
				t.Fatal(reasonText(err))
			}
			got := strings.TrimSpace(strings.Replace(reasonCodes(s.Reasons), string(ReasonInvalidRequest), "", 1))
			if strings.Join(strings.Fields(got), " ") != tc.want {
				t.Fatalf("%q", got)
			}
		})
	}
}

// bareEngine is a moveEngine that says a container it does not have is missing.
type bareEngine struct{ *moveEngine }

func (bareEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return nil, orchestrator.ErrNotFound
}

func (bareEngine) PlanVolume(_ context.Context, _, _ string, d config.VolumeDeclaration) (string, error) {
	return "create " + string(d.Ownership), nil
}

func (bareEngine) LocalImageID(context.Context, string, string) (string, error) { return "", nil }
func (bareEngine) ListHostContainers(context.Context) ([]orchestrator.HostContainer, error) {
	return nil, nil
}
func (bareEngine) ListPublishedPorts(context.Context) ([]orchestrator.PublishedPort, error) {
	return nil, nil
}

// busyEngine also runs a container that writes the app's volume.
type busyEngine struct{ bareEngine }

func (busyEngine) ListHostContainers(context.Context) ([]orchestrator.HostContainer, error) {
	return []orchestrator.HostContainer{{ID: "old", Name: "old-web-1", Image: "busybox", Running: true,
		Mounts: []config.VolumeMount{{Type: "volume", Source: "app_data", Target: "/data"}}}}, nil
}

// The new host takes only what the recipe names, as the recipe says it.
func TestMoveTargetTakesWhatTheRecipeNames(t *testing.T) {
	t.Parallel()
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		if pkl, _ = exec.LookPath("pkl"); pkl == "" {
			t.Skip("Pkl unavailable")
		}
	}
	pkl, err := filepath.Abs(pkl)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// One folder is in another, and one is spelled the long way.
	recipe := `amends "dill.pkl"
engine = "docker"
volumes {
  ["data"] { labels { ["kind"] = "db" } }
  ["media"] { ownership = "external"; engineName = "media" }
}
services { ["web"] { image = "busybox"; restart = "no"; mounts {
  ["/data"] { volume = "data" }
  ["/media"] { volume = "media" }
  ["/conf"] { bind = "./conf" }
  ["/inner"] { bind = "./conf/inner" }
  ["/files"] { bind = "./conf/../files" }
} } }
`
	if err := errors.Join(os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600),
		os.WriteFile(filepath.Join(root, "compose.pkl"), []byte(recipe), 0o600)); err != nil {
		t.Fatal(err)
	}
	old := newMoveHost(t, "old")
	old.pkl = ValidateOptions{PklPath: pkl}
	old.engine.add("app_data", nil)
	old.engine.add("media", nil)
	old.engine.files["app_data"], old.engine.files["media"] = oneFile, oneFile
	for _, dir := range []string{"conf/inner", "files"} {
		path := filepath.Join(old.bind, dir)
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		old.engine.files[filepath.Join(old.bind, strings.TrimSuffix(dir, "/inner"))] = oneFile
	}
	survey, err := old.SurveyMove(t.Context(), "app", Recipe{Root: root, Entrypoint: "compose.pkl", BindRoot: old.bind}, nil)
	if err != nil || reasonCodes(survey.Reasons) != "" {
		t.Fatal(reasonText(err), reasonCodes(survey.Reasons))
	}
	var names []string
	for _, item := range survey.Items {
		names = append(names, item.Name)
	}
	if want := []string{"app_data", "media", "conf", "files"}; !slices.Equal(names, want) {
		t.Fatal(names)
	}
	size, id := uint64(1), uint32(0)
	extra := func(kind ResourceKind, name string) func([]MoveItem) []MoveItem {
		return func(items []MoveItem) []MoveItem {
			return append(items, MoveItem{Kind: kind, Name: name, SizeBytes: &size, MaxID: &id})
		}
	}
	for name, tc := range map[string]struct {
		change func([]MoveItem) []MoveItem
		want   string // the item that stops the move
	}{
		"as surveyed":      {},
		"an extra volume":  {change: extra(Volume, "other"), want: "other"},
		"an extra folder":  {change: extra(Folder, "other"), want: "other"},
		"changed external": {change: func(i []MoveItem) []MoveItem { i[1].External = false; return i }, want: "media"},
		"changed labels":   {change: func(i []MoveItem) []MoveItem { i[0].Labels = map[string]string{"kind": "x"}; return i }, want: "app_data"},
		"changed services": {change: func(i []MoveItem) []MoveItem { i[2].Services = []string{"worker"}; return i }, want: "conf"},
	} {
		t.Run(name, func(t *testing.T) {
			target := newMoveHost(t, "new")
			target.pkl = old.pkl
			target.engines = func(context.Context) (orchestrator.Engine, error) { return bareEngine{target.engine}, nil }
			source := survey
			source.Items = slices.Clone(survey.Items)
			if tc.change != nil {
				source.Items = tc.change(source.Items)
			}
			got, err := target.CheckMoveTarget(t.Context(), "app", Recipe{Root: root, Entrypoint: "compose.pkl", BindRoot: target.bind}, source)
			if err != nil {
				t.Fatal(reasonText(err))
			}
			var stopped []string
			for _, r := range got.Reasons {
				if r.Code == MoveRecipeDiffers && strings.Contains(r.Detail, r.Resource.Name) {
					stopped = append(stopped, r.Resource.Name)
				}
			}
			if strings.Join(stopped, " ") != tc.want {
				t.Fatalf("stopped for %v: %+v", stopped, got.Reasons)
			}
			// The folders have not arrived, which the plan reports on its own.
			if tc.want == "" && got.Plan == nil {
				t.Fatalf("%+v", got)
			}
		})
	}

	// A second copy that already runs there would refuse the up, which is too
	// late once the old one is stopped.
	busy := newMoveHost(t, "new")
	busy.pkl = old.pkl
	busy.engines = func(context.Context) (orchestrator.Engine, error) { return busyEngine{bareEngine{busy.engine}}, nil }
	held, err := busy.CheckMoveTarget(t.Context(), "app", Recipe{Root: root, Entrypoint: "compose.pkl", BindRoot: busy.bind}, survey)
	if err != nil {
		t.Fatal(reasonText(err))
	}
	if !slices.ContainsFunc(held.Reasons, func(r MoveReason) bool { return !r.Warning && r.Resource.Name == "old-web-1" }) {
		t.Fatalf("%+v", held.Reasons)
	}

	// A full path in the old host's folder for the stack is outside of the new
	// one's.
	full := fmt.Sprintf(`amends "compose.pkl"
services { ["web"] { mounts { ["/files"] { bind = %q } } } }
`, filepath.Join(old.bind, "files"))
	if err := os.WriteFile(filepath.Join(root, "full.pkl"), []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	survey, err = old.SurveyMove(t.Context(), "app", Recipe{Root: root, Entrypoint: "full.pkl", BindRoot: old.bind}, nil)
	if err != nil || reasonCodes(survey.Reasons) != "" || len(survey.Items) != 4 {
		t.Fatal(reasonText(err), survey)
	}
	target := newMoveHost(t, "new")
	target.pkl = old.pkl
	target.engines = func(context.Context) (orchestrator.Engine, error) { return bareEngine{target.engine}, nil }
	got, err := target.CheckMoveTarget(t.Context(), "app", Recipe{Root: root, Entrypoint: "full.pkl", BindRoot: target.bind}, survey)
	if err != nil {
		t.Fatal(reasonText(err))
	}
	at := slices.IndexFunc(got.Reasons, func(r MoveReason) bool { return r.Code == MoveRecipeDiffers })
	if at < 0 || got.Reasons[at].Resource.Name != "files" || !strings.Contains(got.Reasons[at].Remedy, "relative to the stack's folder") {
		t.Fatalf("%+v", got.Reasons)
	}
}

func TestMoveMessagesHoldNoUnknownKind(t *testing.T) {
	t.Parallel()
	// A device in the archive never gets a hash, so nothing verifies it.
	old, _, item := movePair(t)
	old.engine.data[item.Name] = moveArchive(t, func(n string, h *tar.Header, _ []byte) {
		if n == "./c" {
			h.Typeflag, h.Linkname = tar.TypeBlock, ""
		}
	})
	_, err := old.ReadMoveData(t.Context(), refTo(item), io.Discard)
	wantReason(t, "a device", err, ReasonCopyFailed)
}

func TestHighestID(t *testing.T) {
	t.Parallel()
	for table, want := range map[string]uint32{
		"0 0 4294967295":                  4294967294,
		"0 1000 1\n1 100000 65536":        65536,
		"0 1000 1\n1 100000 10\n20 200 5": 10,
		"1 1 1":                           0,
		"":                                0,
		"x":                               0,
	} {
		if got := highestID(table); got != want {
			t.Errorf("%q: %d", table, got)
		}
	}
}

// Opening removes what a process that ended left, and not what runs or what
// another Dill on the same engine started.
func TestSweepHelpers(t *testing.T) {
	t.Parallel()
	h := newMoveHost(t, "old")
	h.engine.helpers = map[string]string{"left": "gone", "running": "busy", "other": "elsewhere"}
	ended, err := h.state.LockMove(engineIDOf(t, h), "gone")
	if err != nil {
		t.Fatal(err)
	}
	ended.Release()
	lock, err := h.state.LockMove(engineIDOf(t, h), "busy")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	h.sweepHelpers(t.Context())
	if !maps.Equal(h.engine.helpers, map[string]string{"running": "busy", "other": "elsewhere"}) {
		t.Fatal(h.engine.helpers)
	}
}
