package main

import (
	"context"
	"path/filepath"

	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
)

// fixtureRuns are runs over two new stacks, with steps that send nothing:
// a step on "reports" fails, any other succeeds.
func fixtureRuns(stacks *store.FSStore, dir string) (*runs.Service, error) {
	for _, name := range []string{"reports", "shop"} {
		if _, err := stacks.Create(name, "// synthetic\n"); err != nil {
			return nil, err
		}
	}
	return runs.Open(filepath.Join(dir, "runs.json"), fixtureSteps{}), nil
}

type fixtureSteps struct{}

func (fixtureSteps) Plan(_ context.Context, _ runs.Person, _ string, m runs.Member) runs.Step {
	return runs.Step{Stack: store.TmpName(m.Stack), Host: "alpha", State: runs.Planned, Changes: []string{store.TmpName("recreate container " + m.Stack)}}
}

func (fixtureSteps) Apply(_ context.Context, _ runs.Person, _ string, _ runs.Member, step runs.Step, _ func(string)) runs.Step {
	step.State = runs.Succeeded
	if step.Stack == "reports" {
		step.State, step.Reason = runs.Failed, "execution_failed"
	}
	return step
}

func (s fixtureSteps) Schedule(_ context.Context, _ runs.Run, m runs.Member, _ func(string)) runs.Step {
	return runs.Step{Stack: store.TmpName(m.Stack), State: runs.Succeeded}
}

func (fixtureSteps) Outcome(_ context.Context, step runs.Step) runs.Step { return step }
func (fixtureSteps) CanSchedule() bool                                   { return false }
func (fixtureSteps) Missed(context.Context, runs.Run, string)            {}
