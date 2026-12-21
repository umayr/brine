package hostdeploy

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A delete holds the stack's lock: no request starts until it lets go, and one
// for a stack that is then gone is neither sent nor planned.
func TestNothingStartsForAStackBeingDeleted(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	var gone error
	s.Known = func(string) error { return gone }
	rec, err := s.Plan(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.Hold(context.Background(), in.Stack)
	if err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		_, err := s.Apply(context.Background(), applyIn(rec, in))
		applied <- err
	}()
	select {
	case err := <-applied:
		t.Fatalf("applied while the stack was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	gone = errors.New("not found")
	release()
	if err := <-applied; !errors.Is(err, ErrStackGone) {
		t.Fatalf("apply: %v", err)
	}
	if _, err := s.Plan(context.Background(), in); !errors.Is(err, ErrStackGone) {
		t.Fatalf("plan: %v", err)
	}
	if stored, err := s.Store.Load(in.Stack, rec.RequestID); err != nil || stored.State != StateReviewed {
		t.Fatalf("the request was sent: %+v %v", stored, err)
	}
}
