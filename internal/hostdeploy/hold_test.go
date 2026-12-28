package hostdeploy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// A delete holds the stack's lock: no request starts until it lets go, and one
// for a stack that is then gone is neither sent nor planned.
func TestNothingStartsForAStackBeingDeleted(t *testing.T) {
	t.Parallel()
	f := newFake()
	s, in := setup(t, f)
	var gone error
	s.Known = func(id store.StackID) (*store.Stack, error) { return testStack(id, time.Time{}), gone }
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

// Records outlive a deleted stack. A new stack of the same name is not taken
// for deployed by them, and a review of the old one is not applied to it.
func TestANewStackEarnsNoTrustFromADeletedOne(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.containers = []*agentapi.Container{{Stack: "web"}}
	s, in := setup(t, f)
	born := time.Now().Add(-time.Hour)
	s.Known = func(id store.StackID) (*store.Stack, error) { return testStack(id, born), nil }
	succeeds(f)
	rec, err := s.Plan(context.Background(), in)
	if err != nil || !rec.TakeOver {
		t.Fatalf("first plan: %+v %v", rec, err)
	}
	apply := applyIn(rec, in)
	apply.TakeOver = true
	run, err := s.Apply(context.Background(), apply)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	review, err := s.Plan(context.Background(), in)
	if err != nil || review.TakeOver {
		t.Fatalf("deployed stack: %+v %v", review, err)
	}

	born = time.Now() // deleted and made again
	if _, err := s.Apply(context.Background(), applyIn(review, in)); !errors.Is(err, ErrNotReviewed) {
		t.Fatalf("the old review: %v", err)
	}
	if again, err := s.Plan(context.Background(), in); err != nil || !again.TakeOver {
		t.Fatalf("new stack: %+v %v", again, err)
	}
	if all, err := s.Store.List(in.Stack); err != nil || len(all) < 2 {
		t.Fatalf("history: %d %v", len(all), err)
	}
}
