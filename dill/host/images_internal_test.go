//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// closingEngine is a taggingEngine that a Host may close.
type closingEngine struct{ *taggingEngine }

func (closingEngine) Close() error { return nil }

func TestHoldImages(t *testing.T) {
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
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := openState(t, ctx, dir)
	h := &Host{state: state}
	h.SetEngine(closingEngine{engine})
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
	applying, err := state.ShareImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.HoldImages(ctx); !busy(err) {
		t.Fatal("held during an operation", err)
	}
	applying()

	// Records that cannot be read say nothing about what may go.
	if err := state.WriteSnapshots("e", "other", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, release, err := h.HoldImages(ctx); err == nil || release != nil {
		t.Fatal("held with unreadable records")
	}
	if again, err := state.ShareImages(ctx); err != nil {
		t.Fatal("the failure kept the lock", err)
	} else {
		again()
	}
}
