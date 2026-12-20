package secretfiles

import (
	"errors"
	"github.com/umayr/brine/internal/store"
	"testing"
)

func TestConflictingRequirementsAreRefused(t *testing.T) {
	a := Requirement{Name: "token", Mode: "0400"}
	b := Requirement{Name: "token", UID: 1, Mode: "0400"}
	var safe *Error
	if _, err := normalize([]Requirement{a, b}); !errors.As(err, &safe) || safe.Reason != "conflicting_grants" {
		t.Fatal(err)
	}
	if got, err := normalize([]Requirement{a, a}); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}

func TestEmptyRequirementsSurviveAsAnAppliedRecord(t *testing.T) {
	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("example", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	records := NewStore(dir, stacks)
	if err := records.Submitted("example", "remote:demo", "request", []Requirement{}); err != nil {
		t.Fatal(err)
	}
	if err := records.Succeeded("example", "remote:demo", "request"); err != nil {
		t.Fatal(err)
	}
	required, err := NewStore(dir, stacks).Applied("example", "remote:demo")
	if err != nil || required == nil || len(required) != 0 {
		t.Fatalf("empty record lost: %v %v", required, err)
	}
}
