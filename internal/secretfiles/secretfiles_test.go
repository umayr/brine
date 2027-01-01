package secretfiles

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/testutil"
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
	stacks, err := testutil.NewFSStore(dir)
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

type externalWriter struct{}

func (externalWriter) Write(context.Context, string, Requirement, []byte) error { return ErrExternal }
func (externalWriter) Remove(context.Context, string, string) error             { return nil }
func (externalWriter) Status(context.Context, string, Requirement) (string, bool, error) {
	return "present", false, nil
}

type oneValue struct{}

func (oneValue) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.NewValue([]byte("synthetic"))
}
func (oneValue) ManagedConnections() []secretproviders.Connection { return nil }
func (oneValue) View() secretproviders.View                       { return oneValue{} }

// A file the host refuses to overwrite is not one Brine wrote.
func TestRefusedExternalFileIsNotRecordedAsWritten(t *testing.T) {
	dir := t.TempDir()
	stacks, err := testutil.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("example", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	m := NewManager(NewStore(dir, stacks))
	m.SetProviders(oneValue{})
	binding := &Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}
	if err := m.Store.Set("example", "token", 0, "test", binding); err != nil {
		t.Fatal(err)
	}
	_, err = m.Prepare(context.Background(), "example", "example", LocalTarget,
		func(context.Context) (Writer, error) { return externalWriter{}, nil },
		func(context.Context) ([]Requirement, error) {
			return []Requirement{{Name: "token", Mode: "0400"}}, nil
		})
	if err == nil {
		t.Fatal("an external file was accepted")
	}
	if written, err := m.Store.Written("example", LocalTarget); err != nil || len(written) != 0 {
		t.Fatalf("recorded as written: %v %v", written, err)
	}
}
