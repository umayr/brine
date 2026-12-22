package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
)

func TestRestoreThatRunsOutOfTimeSaysSo(t *testing.T) {
	one := config.GracePeriod(1)
	spec := restoreSpec
	spec.Timeout = &one
	run, engine, _ := restoreSetup(t, spec)
	engine.block = true
	var failure *SnapshotError
	if err := run.save(context.Background(), "db"); !errors.As(err, &failure) ||
		failure.Detail != "the restore ran past its time limit of 1s" {
		t.Fatal(err)
	}
}

// The deployment's time stands still while a restore runs, and everything
// derived from the clock ends with a deadline, not a cancellation.
func TestDeployClock(t *testing.T) {
	clock, stop := newDeployClock(context.Background(), 200*time.Millisecond)
	defer stop()
	child, cancel := context.WithTimeout(clock, time.Hour)
	defer cancel()
	resume := clock.pause()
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
	cancelled, stopCancelled := newDeployClock(parent, time.Hour)
	defer stopCancelled()
	end()
	<-cancelled.Done()
	if !errors.Is(cancelled.Err(), context.Canceled) {
		t.Fatal(cancelled.Err())
	}
}
