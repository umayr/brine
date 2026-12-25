package host_test

import (
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/dag"
)

const mountingJob = `amends "../dill.pkl"
config { engine = "docker"; volumes { ["data"] {} }
  jobs { ["before"] { image = "tool"; command = List("true")
    mounts { new VolumeMount { volume = "data"; target = "/data" } } } }
  services { ["web"] { image = "busybox:" + read("env:VERSION")
    hooks = new { beforeUp { new { job = "before" } } } } }
}
`

const alwaysPulled = `amends "../dill.pkl"
config { engine = "docker"
  services { ["web"] { image = "busybox:" + read("env:VERSION"); pullPolicy = "always" } }
}
`

// Past the slowest pull a test lets finish, also when it waits for others, and
// well before pullHangLimit.
func init() { dag.ImagePullTimeout = 6 * time.Second }

// The request's Timeout bounds health and jobs, not the pulls: each of those
// has its own limit, so that one that never returns still ends.
func TestPullsHaveTheirOwnTimeLimit(t *testing.T) {
	cases := map[string]struct {
		faultCase
		image string
	}{
		"service":      {faultCase{recipe: faultPlain, file: true}, "postgres:2"},
		"always":       {faultCase{recipe: alwaysPulled}, "busybox:2"},
		"job":          {faultCase{recipe: faultJobs}, "busybox"},
		"mounting job": {faultCase{recipe: mountingJob}, "tool"},
		"snapshot":     {faultCase{recipe: faultSnapshot}, "tool"},
	}
	// Two pulls run at a time, so a hung one would hold up a slow one.
	for _, how := range []string{"slow", "hung"} {
		hangs := how == "hung"
		t.Run(how, func(t *testing.T) {
			for name, c := range cases {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					r, _ := c.rig(t, time.Second)
					r.engine.missing = map[string]bool{c.image: true}
					plan, err := r.plan()
					if err != nil {
						t.Fatal(err, detailOf(err))
					}
					if hangs {
						r.engine.pullHangs = true
					} else {
						r.engine.pullTakes = 1200 * time.Millisecond
					}
					res, err := r.apply(plan, 0, "")
					if !hangs {
						if err != nil || res.Outcome != host.OutcomeSucceeded {
							t.Fatal("the pull was cut short: ", err, detailOf(err), res)
						}
						if r.engine.missing[c.image] {
							t.Fatal("nothing was pulled: ", r.engine.log)
						}
						return
					}
					if err == nil && res.Outcome == host.OutcomeSucceeded {
						t.Fatal("succeeded without its image")
					}
					if r.engine.overran != "" {
						t.Fatal("no limit on the pull")
					}
					r.engine.pullHangs, r.timeout = false, 0
					if err := r.again(); err != nil {
						t.Fatal("a second Up: ", err)
					}
				})
			}
		})
	}
}
