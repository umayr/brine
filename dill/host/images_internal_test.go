//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// closingEngine is a taggingEngine that a Host may close, with these stacks.
type closingEngine struct {
	*taggingEngine
	stacks *[]orchestrator.StackStatus
}

func (closingEngine) Close() error { return nil }

func (e closingEngine) ListStacks(context.Context) ([]orchestrator.StackStatus, error) {
	return *e.stacks, nil
}

// stateDir is a folder a State may be opened in.
func stateDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHoldImages(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	engine := &taggingEngine{}
	engine.tags = []orchestrator.TaggedImage{
		{Ref: orchestrator.KeptRepository("app", "web") + ":1-x", ID: id("1")},
		{Ref: snapshotTag("s1"), ID: id("2")},
		{Ref: "localhost/dill-other/x:y", ID: id("3")},
		{Ref: "nginx:1", ID: id("4")},
	}
	state := openState(t, ctx, stateDir(t))
	h := &Host{state: state}
	var stacks []orchestrator.StackStatus
	h.SetEngine(closingEngine{engine, &stacks})
	if err := state.WriteSnapshots("e", "app", []byte(`{"records":[
		{"id":"a","state":"saved","imageId":"`+id("5")+`"},
		{"id":"b","state":"unknown","imageId":"`+id("6")+`"},
		{"id":"c","state":"removed","imageId":"`+id("7")+`"}],
		"images":{"db":"`+id("8")+`"}}`)); err != nil {
		t.Fatal(err)
	}
	kept, release, err := h.HoldImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]ImageUse{}
	for c, use := range map[string]ImageUse{"1": ImageGoBack, "2": ImageSnapshot, "3": ImageNamed, "5": ImageSnapshot, "6": ImageSnapshot, "8": ImageSnapshot} {
		want[id(c)[7:]] = use
	}
	if !maps.Equal(kept, want) {
		t.Fatal(kept)
	}

	// A second removal is refused, and an Apply waits.
	busy := func(err error) bool {
		var failure *Error
		return errors.As(err, &failure) && failure.Reason == ReasonStackBusy
	}
	if _, _, err := h.HoldImages(ctx); !busy(err) {
		t.Fatal("held twice", err)
	}
	release()
	applying, err := state.ShareImages(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.HoldImages(ctx); !busy(err) {
		t.Fatal("held during an operation", err)
	}
	applying()

	// A snapshot that does not say its image says nothing about what may go.
	if err := state.WriteSnapshots("e", "other", []byte(`{"records":[{"id":"n","state":"saved"}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, release, err := h.HoldImages(ctx); err == nil {
		release()
		t.Fatal("held with a snapshot of an unknown image")
	}

	// Records that cannot be read say nothing about what may go.
	if err := state.WriteSnapshots("e", "other", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, release, err := h.HoldImages(ctx); err == nil || release != nil {
		t.Fatal("held with unreadable records")
	}
	if again, err := state.ShareImages(ctx, nil); err != nil {
		t.Fatal("the failure kept the lock", err)
	} else {
		again()
	}
}

// What the recipes of a stack name is kept, the images of snapshot commands and
// jobs too; a stack with containers and no note is not known.
func TestKeptImagesOfRecipes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dir := stateDir(t)
	state := openState(t, ctx, dir)
	stacks := []orchestrator.StackStatus{{Name: "app"}}
	h := &Host{state: state}
	// The fake names an image by its reference.
	h.SetEngine(closingEngine{&taggingEngine{}, &stacks})

	var failure *Error
	if _, err := h.KeptImages(ctx); !errors.As(err, &failure) || failure.Reason != ReasonImagesUnknown || failure.Detail != "app" {
		t.Fatal(err)
	}
	cfg := &config.DillConfig{
		Services: map[string]*config.Service{"db": {Image: "db:1", Snapshot: &config.Snapshot{Image: "saver:1"}}},
		Jobs:     map[string]*config.Job{"migrate": {Image: "migrate:1"}},
	}
	note := func(deployed bool, refs []config.ImageRef) {
		t.Helper()
		if err := state.NoteImages(ctx, "app", refs, deployed); err != nil {
			t.Fatal(err)
		}
	}
	keeps := func(want ...string) {
		t.Helper()
		kept, err := h.KeptImages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(kept)); !slices.Equal(got, want) {
			t.Fatal(got)
		}
	}
	note(true, cfg.ImageRefs())
	keeps("db:1", "migrate:1", "saver:1")
	// A recipe only planned, or that failed, adds to what the deployed one names.
	note(false, []config.ImageRef{{Reference: "db:2"}})
	keeps("db:1", "db:2", "migrate:1", "saver:1")
	note(true, []config.ImageRef{{Reference: "db:2"}})
	keeps("db:2")
}

// A removal gives way to an operation that waits, and the operation gets the
// lock when the one image is done.
func TestRemovalGivesWay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	state := openState(t, ctx, stateDir(t))
	release, err := state.HoldImages()
	if err != nil {
		t.Fatal(err)
	}
	waiting, got := make(chan struct{}), make(chan func(), 1)
	go func() {
		done, err := state.ShareImages(ctx, func() { close(waiting) })
		if err != nil {
			t.Error(err)
			done = func() {}
		}
		got <- done
	}()
	<-waiting
	release()
	// Before or after the deploy has the lock, the next image is not held.
	if again, err := state.HoldImages(); err == nil {
		again()
		t.Fatal("held while a deploy waits")
	}
	(<-got)()
	if again, err := state.HoldImages(); err != nil {
		t.Fatal(err)
	} else {
		again()
	}
}
