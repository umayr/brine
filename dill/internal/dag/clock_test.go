package dag

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The deployment's time stands still while a restore runs, and everything
// derived from the clock ends with a deadline, not a cancellation.
func TestClock(t *testing.T) {
	t.Parallel()
	clock, stop := NewClock(context.Background(), 200*time.Millisecond)
	defer stop()
	child, cancel := context.WithTimeout(clock, time.Hour)
	defer cancel()
	resume := clock.Pause()
	time.Sleep(300 * time.Millisecond)
	if err := child.Err(); err != nil {
		t.Fatal("ended while paused: ", err)
	}
	resume()
	select {
	case <-child.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("never ended")
	}
	if !errors.Is(child.Err(), context.DeadlineExceeded) || !errors.Is(clock.Err(), context.DeadlineExceeded) {
		t.Fatal(child.Err(), clock.Err())
	}

	parent, end := context.WithCancel(context.Background())
	cancelled, stopCancelled := NewClock(parent, time.Hour)
	defer stopCancelled()
	end()
	<-cancelled.Done()
	if !errors.Is(cancelled.Err(), context.Canceled) {
		t.Fatal(cancelled.Err())
	}
}
