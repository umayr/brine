package planstate

import (
	"testing"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// A newly synced Git revision must invalidate a tag taken from the displayed plan.
func TestTagChangesWithGitRevision(t *testing.T) {
	run := &dill.Runner{Profile: "legacy"}
	stack := &store.Stack{Name: "demo", Git: &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", LastCommit: "aaaaaaa"}}
	before, err := Tag(stack, run)
	if err != nil {
		t.Fatal(err)
	}
	same, err := Tag(stack, run)
	if err != nil || same != before {
		t.Fatalf("tag not stable for identical inputs: %v", err)
	}
	next := *stack
	git := *stack.Git
	git.LastCommit = "bbbbbbb"
	next.Git = &git
	after, err := Tag(&next, run)
	if err != nil || after == before {
		t.Fatal("new Git revision did not invalidate tag")
	}
}
