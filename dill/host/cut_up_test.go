//go:build linux || darwin

package host_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const cutRecipe = `amends "../dill.pkl"
engine = "docker"; services {
["b"] { image = "busybox:" + read("env:VERSION"); restart = "no" }
["later"] { image = "busybox:" + read("env:VERSION"); restart = "no"; dependsOn { ["b"] {} } }
when (read("env:VERSION") == "2") { ["a"] { image = "busybox"; restart = "no" } }
}
`

// A service whose stop has begun is replaced though the deploy fails or is
// cancelled meanwhile, and the result says what was done to each.
func TestUpCutShortNamesWhatItDid(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "another service fails", true: "cancelled"}[cancelled], func(t *testing.T) {
			r := newUpRig(t, cutRecipe, nil)
			r.timeout = unhurried
			r.up()
			before, later := r.container("b"), r.container("later")
			r.vars["VERSION"] = "2"
			plan, err := r.plan()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopping, over := make(chan struct{}), make(chan struct{})
			r.engine.arrives = func(method, path string) {
				switch {
				case strings.HasSuffix(path, before.id+"/stop"):
					close(stopping)
					if cancelled {
						cancel()
					} else {
						<-over
					}
					time.Sleep(100 * time.Millisecond) // the run learns that it is over
				case strings.HasSuffix(path, "/start") && !strings.Contains(path, before.id):
					select {
					case <-over:
					default:
						<-stopping
					}
				}
			}
			r.engine.refuse = func(method, path string) bool {
				if cancelled || !strings.HasSuffix(path, "/start") {
					return false
				}
				select {
				case <-over:
					return false
				default:
					close(over)
					return true // of a
				}
			}
			res, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest}, nil)
			want := host.OutcomeFailed
			if cancelled {
				want = host.OutcomeCancelled
			}
			if err == nil || res.Outcome != want {
				t.Fatal(res.Outcome, err)
			}
			if now := r.container("b"); now.id == before.id || now.status != "running" {
				t.Errorf("b was left %q", now.status)
			}
			if now := r.container("later"); now.id != later.id || now.status != "running" {
				t.Errorf("later was touched: %q", now.status)
			}
			for _, it := range res.Resources {
				switch it.Resource.Service {
				case "b":
					if it.State != host.ResourceFailed || it.Detail != "started, health not checked" || it.ContainerID == "" {
						t.Errorf("b: %+v", it)
					}
				case "later":
					if it.State != host.ResourceNotAttempted {
						t.Errorf("later: %+v", it)
					}
				}
			}
		})
	}
}
