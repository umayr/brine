package core

import (
	"slices"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/plan"
)

// An up that restarts a network owner in place restarts what shares its
// network, and leaves alone what is replaced anyway and what shares another's.
func TestUpRestartsSharersOfARestartedOwner(t *testing.T) {
	services := map[string]*config.Service{"vpn": {}, "web": {NetworkOwner: "vpn"}, "new": {NetworkOwner: "vpn"}, "proxy": {}, "other": {NetworkOwner: "proxy"}}
	out := plan.Plan{Changes: []plan.Change{
		{Service: "new", Kind: plan.KindCreate}, {Service: "other", Kind: plan.KindNoop}, {Service: "proxy", Kind: plan.KindNoop},
		{Service: "vpn", Kind: plan.KindRestart}, {Service: "web", Kind: plan.KindNoop},
	}}
	restartSharers(&out, services)
	var got []plan.ChangeKind
	for _, c := range out.Changes {
		got = append(got, c.Kind)
	}
	if want := []plan.ChangeKind{plan.KindCreate, plan.KindNoop, plan.KindNoop, plan.KindRestart, plan.KindRestart}; !slices.Equal(got, want) {
		t.Fatalf("kinds %v, want %v", got, want)
	}
}
