package moves

import (
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestARunningMoveHoldsItsNameOnBothHosts(t *testing.T) {
	t.Parallel()
	s := &Service{all: map[store.StackID]*Move{}}
	m := &Move{Stack: "a", Name: "dns", State: Moving, From: Host{ID: "local"}, To: Host{ID: "h1"}}
	s.all[m.Stack] = m
	s.publish()
	for _, host := range []string{"local", "h1"} {
		if !s.Holds(host, "dns", "b") {
			t.Errorf("%s is free", host)
		}
	}
	if s.Holds("h1", "dns", "a") || s.Holds("h2", "dns", "b") || s.Holds("h1", "web", "b") {
		t.Error("held for the move's own stack, another host or another name")
	}
	m.State = Done
	s.publish()
	if s.Holds("h1", "dns", "b") {
		t.Error("held after the move ended")
	}
}
