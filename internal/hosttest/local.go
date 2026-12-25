package hosttest

import (
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// Local is ag with an engine, a runner and the stacks' variables, which are in dir,
// each made up where ag has none; ag may be nil.
func Local(t testing.TB, ag agent.Agent, stacks *store.FSStore, dir string) agent.Agent {
	t.Helper()
	if ag == nil {
		ag = agent.NewLocalAgent(nil, nil)
	}
	eng, runner := ag.Engine(), ag.Dill()
	if guard, ok := eng.(*engine.LifecycleGuard); ok {
		eng = guard.Engine
	}
	if eng == nil {
		// One that only does what every engine does.
		eng = struct{ engine.Engine }{NewEngine("local-engine")}
	}
	if runner == nil {
		runner = dill.New()
	}
	if runner.Variables == nil {
		var err error
		if runner.Variables, err = configvars.New(dir, stacks); err != nil {
			t.Fatal(err)
		}
	}
	return agent.NewLocalAgent(eng, runner)
}
