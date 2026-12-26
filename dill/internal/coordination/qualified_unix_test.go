//go:build linux || darwin

package coordination

import (
	"context"
	"errors"
	"testing"
)

func TestHoldQualifiedExcludesTheQualifiedJournal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openState(t, stateDir(t))
	release, err := s.HoldQualified(ctx, "daemon-0001", "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.HoldQualified(ctx, "daemon-0001", "app", nil); !errors.Is(err, ErrStackBusy) {
		t.Fatalf("second hold: %v", err)
	}
	if _, err := s.HoldQualified(ctx, "daemon-0001", "other", nil); err != nil {
		t.Fatalf("other stack: %v", err)
	}
	release()
	release, err = s.HoldQualified(ctx, "daemon-0001", "app", nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
