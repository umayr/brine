//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// taggingEngine is a keeperEngine that also removes forced, and has no
// containers.
type taggingEngine struct {
	keeperEngine
	tagErr, removeErr error
	forced            []string
	onRemove          func(ref string)
}

func (e *taggingEngine) TagImage(ctx context.Context, id, repository, tag string) error {
	if e.tagErr != nil {
		return e.tagErr
	}
	return e.keeperEngine.TagImage(ctx, id, repository, tag)
}
func (e *taggingEngine) RemoveImage(ctx context.Context, ref string, force bool) error {
	if e.onRemove != nil {
		e.onRemove(ref)
	}
	if force {
		e.forced = append(e.forced, ref)
		return nil
	}
	if e.removeErr != nil {
		return e.removeErr
	}
	return e.keeperEngine.RemoveImage(ctx, ref, false)
}
func (e *taggingEngine) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	return nil, orchestrator.ErrNotFound
}
func (e *taggingEngine) refs() []string {
	var out []string
	for _, t := range e.tags {
		out = append(out, t.Ref)
	}
	slices.Sort(out)
	return out
}

func snapshotTag(id string) string {
	return orchestrator.SnapshotImageRepository("app", "db") + ":" + id
}

// saves runs one save of db in a request of its own.
func saves(t *testing.T, a *applyRun, request, image string) (*snapshotRecords, string, *item) {
	t.Helper()
	next := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, engine: a.engine, out: newEmitter(request, nil),
		byKey: map[string]*item{}, ev: a.ev, req: ApplyRequest{RequestID: strings.Repeat(request, 32)}}
	records := &snapshotRecords{a: next}
	id, err := records.Saving("db", image)
	if err != nil {
		t.Fatal(err)
	}
	return records, id, next.byKey[key(Snapshot, id)]
}

// Each save tags its image before the command runs. The tag goes once the
// record says the save failed, and stays for one saved or unknown.
func TestSnapshotImageOfASave(t *testing.T) {
	t.Parallel()
	a, _ := leftoverRun(t)
	engine := &taggingEngine{}
	a.engine = engine
	engine.onRemove = func(ref string) {
		file, err := a.h.readSnapshots("DAEMON", "app")
		i := slices.IndexFunc(file.Records, func(r SnapshotRecord) bool { return strings.HasSuffix(ref, ":"+r.ID) })
		if err != nil || i < 0 || file.Records[i].State != SnapshotFailed {
			t.Error("removed before its record said so:", ref, file.Records)
		}
	}
	var want []string
	for request, state := range map[string]core.SnapshotState{"b": core.SnapshotSaved, "c": core.SnapshotFailed, "d": core.SnapshotUnknown} {
		records, id, _ := saves(t, a, request, "sha256:"+request)
		if !slices.Contains(engine.refs(), snapshotTag(id)) {
			t.Fatal("no tag before the command:", engine.refs())
		}
		if err := records.Saved("db", id, state, "why", true); err != nil {
			t.Fatal(err)
		}
		if state != core.SnapshotFailed {
			want = append(want, snapshotTag(id))
		}
	}
	slices.Sort(want)
	if got := engine.refs(); !slices.Equal(got, want) {
		t.Fatal(got, want)
	}

	// One that cannot be removed fails nothing.
	engine.onRemove, engine.removeErr = nil, errors.New("in use")
	records, id, it := saves(t, a, "e", "sha256:e")
	if err := records.Saved("db", id, core.SnapshotFailed, "the command exited 3", true); err != nil || it.res.Detail != "the command exited 3" {
		t.Fatal(err, it.res)
	}
}

func TestSnapshotImageCannotBeTagged(t *testing.T) {
	t.Parallel()
	a, _ := leftoverRun(t)
	a.engine = &taggingEngine{tagErr: errors.New("disk full")}
	next := &applyRun{h: a.h, stack: a.stack, engineID: a.engineID, engine: a.engine, out: newEmitter("f", nil),
		byKey: map[string]*item{}, ev: a.ev, req: ApplyRequest{RequestID: strings.Repeat("f", 32)}}
	if _, err := (&snapshotRecords{a: next}).Saving("db", "sha256:one"); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	it := next.items[0]
	if it.res.State != ResourceFailed || it.res.Reason != ReasonSnapshotFailed || !it.res.Stopped || !strings.Contains(it.res.Detail, "disk full") {
		t.Fatal(it.res)
	}
	file, err := a.h.readSnapshots("DAEMON", "app")
	if err != nil || file.Records[len(file.Records)-1].State != SnapshotFailed {
		t.Fatal(file.Records, err)
	}
}

// An image that is gone does not fail the save, which says it cannot be
// restored.
func TestSnapshotImageGone(t *testing.T) {
	t.Parallel()
	a, _ := leftoverRun(t)
	engine := &taggingEngine{keeperEngine: keeperEngine{gone: map[string]bool{"sha256:gone": true}}}
	a.engine = engine
	records, id, it := saves(t, a, "b", "sha256:gone")
	if err := records.Saved("db", id, core.SnapshotSaved, "", true); err != nil {
		t.Fatal(err)
	}
	if it.res.State != ResourceDone || it.res.Detail != imageGone || len(engine.tags) != 0 {
		t.Fatal(it.res, engine.tags)
	}
}

// Expiry removes the expired one's tag, and a tidy those whose record says that
// they expired or failed. One without a record stays.
// What a request restores or a marked service needs keeps its own, and nothing
// else is touched.
func TestSnapshotImageTidy(t *testing.T) {
	t.Parallel()
	a, ctx := leftoverRun(t)
	engine := &taggingEngine{}
	a.engine = engine
	a.ev.cfg.Services["db"].Snapshot.Keep = config.SnapshotKeep{Count: 2}
	id := func(c string) string { return strings.Repeat(c, 32) }
	record := func(c string, state SnapshotState) SnapshotRecord {
		return SnapshotRecord{ID: id(c), Service: "db", State: state}
	}
	if err := (&snapshotRecords{a: a}).change(func(f *snapshotFile) {
		f.Records = []SnapshotRecord{record("1", SnapshotSaved), record("2", SnapshotSaved), record("3", SnapshotSaved),
			record("4", SnapshotSaved), record("5", SnapshotFailed), record("6", SnapshotUnknown), record("7", SnapshotSaving),
			record("8", SnapshotExpired), record("9", SnapshotExpired), record("a", SnapshotExpired), record("b", SnapshotSaved)}
		f.Restores = map[string]*restoreNote{"db": {SnapshotID: id("9"), Safety: id("a")}}
	}); err != nil {
		t.Fatal(err)
	}
	a.req.Request.Restore = map[string]string{"db": id("1")}
	for _, c := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "a", "b", "c"} {
		engine.tags = append(engine.tags, orchestrator.TaggedImage{Ref: snapshotTag(id(c)), ID: c})
	}
	others := []string{
		orchestrator.KeptRepository("app", "db") + ":1-" + id("5") + id("5"),
		orchestrator.SnapshotImageRepository("other", "db") + ":" + id("5"),
		orchestrator.SnapshotImageRepository("app", "db") + ":latest",
		"localhost/dill-snapshot/mine:" + id("5"),
		"docker.io/library/app:" + id("5"),
	}
	for _, ref := range others {
		engine.tags = append(engine.tags, orchestrator.TaggedImage{Ref: ref, ID: "x"})
	}
	a.tidySnapshots(ctx, engine)
	a.tidySnapshotImages(ctx, engine)
	// Kept: 1 restored, 4 and b the newest two, 6 unknown, 7 saving, 9 and a
	// held by the mark, c without a record.
	var want []string
	for _, c := range []string{"1", "4", "6", "7", "9", "a", "b", "c"} {
		want = append(want, snapshotTag(id(c)))
	}
	want = append(want, others...)
	slices.Sort(want)
	if got := engine.refs(); !slices.Equal(got, want) {
		t.Fatal("left:", got)
	}
}

// The tags of saves that are over go after any request that succeeded, also one
// that saves nothing, keeps no replaced images and changed nothing. A refused
// request removes none.
func TestSnapshotImageTidyWithoutSaves(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		left int
	}{"succeeded": {nil, 0}, "refused": {errors.New("refused"), 1}} {
		t.Run(name, func(t *testing.T) {
			a, ctx := leftoverRun(t)
			engine := &taggingEngine{}
			a.engine = engine
			a.h.engines = func(context.Context) (orchestrator.Engine, error) { return closable{engine}, nil }
			a.ev.cfg.Services["db"].Snapshot = nil
			id := strings.Repeat("5", 32)
			if err := (&snapshotRecords{a: a}).change(func(f *snapshotFile) {
				f.Records = []SnapshotRecord{{ID: id, Service: "db", State: SnapshotRemoved}}
			}); err != nil {
				t.Fatal(err)
			}
			engine.tags = []orchestrator.TaggedImage{{Ref: snapshotTag(id), ID: "one"}}
			a.tidyKept(ctx, test.err)
			if got := engine.refs(); len(got) != test.left {
				t.Fatal("left:", got)
			}
		})
	}
}

type closable struct{ *taggingEngine }

func (closable) Close() error { return nil }

// oneImage has the image one under every name.
type oneImage struct{ *taggingEngine }

func (oneImage) LocalImageID(context.Context, string, string) (string, error) { return "one", nil }

// Tags of snapshots are not among those of replaced images, so neither trimming
// nor teardown's plan has them. An image one holds is untagged of the recipe's
// name alone, unless it has another name besides.
func TestSnapshotImageBesideOtherNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, test := range map[string]struct {
		others []string
		held   bool
	}{
		"the recipe's alone": {others: []string{"docker.io/library/app:1"}, held: true},
		"none":               {held: true},
		"another besides":    {others: []string{"docker.io/library/app:1", "registry/mine:1"}},
	} {
		engine := &taggingEngine{}
		engine.tags = []orchestrator.TaggedImage{{Ref: snapshotTag(strings.Repeat("1", 32)), ID: "sha256:one"}}
		for _, ref := range test.others {
			engine.tags = append(engine.tags, orchestrator.TaggedImage{Ref: ref, ID: "sha256:one"})
		}
		kept, err := orchestrator.KeptImages(ctx, engine, "app")
		if err != nil || len(kept) != 0 {
			t.Fatal(name, kept, err)
		}
		a := tearingDown(t, oneImage{engine}, &core.StackRemoval{Images: []core.ImageRef{{Name: "app:1", ID: "one"}}}, leaving(Image, "app:1"))
		if err := a.tearDown(ctx); err != nil {
			// By ID, which is not forced.
			t.Fatal(name, err)
		}
		if got := slices.Equal(engine.forced, []string{"app:1"}); got != test.held {
			t.Error(name, engine.forced, engine.removed)
		}
		if !test.held && !slices.Equal(engine.removed, []string{"one"}) {
			t.Error(name, engine.removed)
		}
	}
}
