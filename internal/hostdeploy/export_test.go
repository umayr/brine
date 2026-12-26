package hostdeploy

import (
	"context"
	"testing"
	"time"

	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// Bare is a Service of stacks that are always there, need nobody's approval and
// are not being moved. A test changes the rule it is about.
func Bare(t testing.TB, dir Directory, st *Store, secrets *secretfiles.Manager) *Service {
	t.Helper()
	s, err := New(Deps{
		Dir: dir, Store: st, Secrets: secrets, Agents: noAgents{},
		Known:           func(string) (time.Time, error) { return time.Time{}, nil },
		StackState:      func() (string, error) { return "", nil },
		Approval:        func(string) (*store.Approval, error) { return nil, nil },
		Changers:        func(string) ([]string, error) { return nil, nil },
		ChangesDeployed: func(string, time.Time) error { return nil },
		Current:         func(context.Context, string) (Source, string, error) { return Source{}, "", nil },
		Moving:          func(string) error { return nil },
		Moved:           func(string, string) string { return "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type noAgents struct{}

func (noAgents) AgentUnseen(string) (bool, error)        { return false, nil }
func (noAgents) SourceMoved(string) (bool, error)        { return false, nil }
func (noAgents) SourceRestored(string) (bool, error)     { return false, nil }
func (noAgents) AgentSourceSeen(string, time.Time) error { return nil }

// A service that lacks one of its rules is not made.
func TestAServiceNeedsItsRules(t *testing.T) {
	t.Parallel()
	whole := Bare(t, dir{}, NewStore(t.TempDir()), nil).Deps
	for name, without := range map[string]func(*Deps){
		"Dir": func(d *Deps) { d.Dir = nil }, "Store": func(d *Deps) { d.Store = nil }, "Known": func(d *Deps) { d.Known = nil },
		"StackState": func(d *Deps) { d.StackState = nil }, "Approval": func(d *Deps) { d.Approval = nil }, "Changers": func(d *Deps) { d.Changers = nil },
		"ChangesDeployed": func(d *Deps) { d.ChangesDeployed = nil }, "Current": func(d *Deps) { d.Current = nil }, "Agents": func(d *Deps) { d.Agents = nil },
		"Moving": func(d *Deps) { d.Moving = nil }, "Moved": func(d *Deps) { d.Moved = nil },
	} {
		d := whole
		without(&d)
		if s, err := New(d); err == nil || s != nil {
			t.Errorf("a service was made without %s", name)
		}
	}
}
