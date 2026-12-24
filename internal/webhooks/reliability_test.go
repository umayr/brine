package webhooks

import (
	"context"
	"testing"
	"time"
)

func TestReliabilityIsKeptPerStack(t *testing.T) {
	r := newAppRig(t)
	ctx := context.Background()
	off := false
	if err := r.s.SetStackReliability(ctx, appStack.ID, StackReliability{StartHeld: &off, Tries: 1}); err != nil {
		t.Fatal(err)
	}
	all, err := r.s.Reliability(ctx)
	if err != nil || all != reliabilityDefaults() {
		t.Fatalf("%+v: %v", all, err)
	}
	own, err := r.s.StackReliability(ctx, appStack.ID)
	if got := all.Over(own); err != nil || got.StartHeld || got.Tries != 1 || got.Minutes != all.Minutes {
		t.Fatalf("%+v: %v", got, err)
	}
	if other, err := r.s.StackReliability(ctx, "st_other"); err != nil || other != (StackReliability{}) {
		t.Fatalf("another stack: %+v: %v", other, err)
	}
	tried := KeptApp{Restarts: 2, At: r.now.UTC()}
	if err := r.s.KeepApp(ctx, appStack, appTarget, tried, "", "", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := r.s.KeptApp(ctx, appStack.ID, appTarget.ID); err != nil || got.Restarts != 2 || !got.At.Equal(tried.At) {
		t.Fatalf("%+v: %v", got, err)
	}
	// A deleted stack leaves neither.
	if err := r.s.DeleteStackTriggers(ctx, appStack.ID); err != nil {
		t.Fatal(err)
	}
	own, err = r.s.StackReliability(ctx, appStack.ID)
	kept, keptErr := r.s.KeptApp(ctx, appStack.ID, appTarget.ID)
	if err != nil || keptErr != nil || own != (StackReliability{}) || kept != (KeptApp{}) {
		t.Fatalf("after the delete: %+v %+v", own, kept)
	}
	// What cannot be read is an error, never the default.
	if _, err := r.s.db.Exec("INSERT INTO reliability(stack,value) VALUES('','{')"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Reliability(ctx); err == nil {
		t.Error("a damaged setting was read")
	}
}

func TestLateStorageIsToldOnceAndOver(t *testing.T) {
	r := newAppRig(t)
	tell := func(kept KeptApp, event, reason string) string {
		t.Helper()
		*r.now = r.now.Add(time.Hour)
		if err := r.s.KeepApp(context.Background(), appStack, appTarget, kept, event, reason, []string{"web"}); err != nil {
			t.Fatal(err)
		}
		return r.sent()
	}
	for reason, words := range lateWords {
		r.want(tell(KeptApp{Storage: reason}, StorageLate, reason), words)
		r.want(tell(KeptApp{}, StorageBack, ""), "fine again")
	}
	r.want(tell(KeptApp{Spent: "spent"}, RestartsSpent, ""), "still unhealthy after its restarts: web")
	r.want(tell(KeptApp{Spent: "spent"}, "", ""), "")
}
