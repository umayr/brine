package dill

import (
	"context"
	"os"
	"testing"

	"github.com/umayr/brine/internal/secretbindings"
)

// A process quarantine record left by an earlier release keeps its stack
// refused at the stack lock, across a restart, until it is recovered offline.
// Other stacks are not affected.
func TestQuarantineRecordRefusesTheStackLock(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	q, err := secretbindings.NewQuarantine(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Begin(secretbindings.DeploymentID("synthetic")); err != nil {
		t.Fatal(err)
	}
	reopened, err := secretbindings.NewQuarantine(root)
	if err != nil {
		t.Fatal(err)
	}
	r := New()
	r.ConfigureQuarantine(reopened)
	if unlock, err := r.LockStackContext(context.Background(), "synthetic"); err == nil {
		unlock()
		t.Fatal("a quarantined stack was admitted")
	}
	unlock, err := r.LockStackContext(context.Background(), "unrelated")
	if err != nil {
		t.Fatalf("another stack was refused: %v", err)
	}
	unlock()
}
