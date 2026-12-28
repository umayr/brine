package git

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
)

type noStatus struct{}

func (noStatus) UpdateGitStatus(store.StackID, string, string, time.Time) error { return nil }
func (noStatus) RecordChange(store.StackID, string) error                       { return nil }

// A branch changed in Git settings is not silently ignored: the pull says so,
// and the remote's version takes the checkout there.
func TestChangedBranchIsRefusedThenTaken(t *testing.T) {
	clone := behind(t)
	ctx, r := context.Background(), New()
	origin := gitCmd(t, clone, "remote", "get-url", "origin")[len("file://"):]
	origin = filepath.Clean(origin[:len(origin)-1])
	gitCmd(t, origin, "checkout", "--quiet", "-b", "release")
	put(t, filepath.Join(origin, "file"), "released")
	gitCmd(t, origin, "commit", "--quiet", "-am", "released")
	if _, _, err := PullAndRecord(ctx, r, noStatus{}, "demo", clone, &store.GitSource{Branch: "release"}); !errors.Is(err, ErrBranchChanged) {
		t.Fatalf("pull: %v", err)
	}
	review, err := r.ReviewRemote(ctx, clone, "release")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.UseRemote(ctx, clone, "release", review.Token, nil); err != nil {
		t.Fatal(err)
	}
	if branchOf(t, clone) != "release" || read(t, filepath.Join(clone, "file")) != "released" {
		t.Fatal("the checkout is not on the new branch")
	}
	// Later pulls follow it.
	put(t, filepath.Join(origin, "file"), "released again")
	gitCmd(t, origin, "commit", "--quiet", "-am", "again")
	changed, _, err := PullAndRecord(ctx, r, noStatus{}, "demo", clone, &store.GitSource{Branch: "release"})
	if err != nil || !changed || read(t, filepath.Join(clone, "file")) != "released again" {
		t.Fatalf("pull afterwards: %v %v", changed, err)
	}
}
