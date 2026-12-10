//go:build linux || darwin

package targetregistry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestChangedHTTPSEnrollmentCannotReadPreviousHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dir := privateRegistryDir(t)
	if err := Init(dir); err != nil {
		t.Fatal(err)
	}
	r, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := syntheticHistoryTarget("example")
	replacement := old
	replacement.HTTPSPairing = PairingSecret(strings.Replace(string(old.HTTPSPairing), "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", 1))
	if replacement == old || replacement.Validate() != nil {
		t.Fatal("replacement must be a different, valid HTTPS enrollment")
	}
	if err := r.AddContext(ctx, old, old); err != nil {
		t.Fatal(err)
	}
	acquire := func(want Record) (HistoryIncarnation, *ReadLease) {
		t.Helper()
		got, id, lease, err := r.AcquireHistoryRead(ctx, want.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			_ = lease.Close()
			t.Fatal("history lease returned a different enrollment")
		}
		return id, lease
	}
	id1, lease := acquire(old)
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}

	// At revision 1 the candidate is valid but not a successor. Using the
	// required successor revision makes the candidate an invalid HTTPS record.
	if err := r.UpdateContext(ctx, old, replacement, ReviewedUpdate{old, replacement}); !errors.Is(err, ErrConflict) {
		t.Fatalf("in-place HTTPS update at revision 1: %v", err)
	}
	next := replacement
	next.Revision++
	if err := r.UpdateContext(ctx, old, next, ReviewedUpdate{old, next}); err == nil {
		t.Fatal("in-place HTTPS update at revision 2 admitted")
	}
	after, lease := acquire(old)
	if err := lease.Close(); err != nil || after != id1 {
		t.Fatal("rejected update changed current history association")
	}
	if err := r.ForgetHTTPS(ctx, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, lease, err := r.AcquireHistoryRead(ctx, old.ID); !errors.Is(err, ErrNotFound) || lease != nil {
		if lease != nil {
			_ = lease.Close()
		}
		t.Fatal("forgotten enrollment is still accessible")
	}
	if err := r.AddContext(ctx, replacement, replacement); err != nil {
		t.Fatal(err)
	}
	id2, lease := acquire(replacement)
	if err := lease.Close(); err != nil || id2 == id1 {
		t.Fatalf("replacement reused the earlier history incarnation: %v", err)
	}
}
