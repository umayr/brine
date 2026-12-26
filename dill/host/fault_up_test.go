//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// faultCase is one kind of Up: what runs before, and what it changes.
type faultCase struct {
	recipe   string
	rollback bool
	// file says that web binds app.conf, which the Up replaces.
	file bool
}

const faultPlain = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["db"] { image = "postgres:" + read("env:VERSION") }
  ["web"] { image = "busybox"; dependsOn { new { service = "db" } }
    mounts { new BindMount { source = "./app.conf"; target = "/etc/app.conf" } } }
} }
`

const faultRollback = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["db"] { image = "postgres:" + read("env:VERSION") }
  ["web"] { image = "busybox:" + read("env:VERSION"); dependsOn { new { service = "db" } } }
} }
`

const faultSnapshot = `amends "../dill.pkl"
config { engine = "docker"; volumes { ["data"] {} }; services {
  ["db"] { image = "postgres:" + read("env:VERSION")
    mounts { new VolumeMount { volume = "data"; target = "/data" } }
    snapshot { image = "tool"; save = List("dump"); restore = List("load"); keep { count = 3 }
      mounts { new VolumeMount { volume = "data"; target = "/data" } } } }
  ["web"] { image = "busybox"; dependsOn { new { service = "db" } } }
} }
`

const faultJobs = `amends "../dill.pkl"
config { engine = "docker"
  jobs {
    ["before"] { image = "busybox"; command = List("true") }
    ["after"] { image = "busybox"; command = List("true") }
  }
  services {
    ["web"] { image = "busybox:" + read("env:VERSION")
      hooks = new { beforeUp { new { job = "before" } }; afterUp { new { job = "after" } } } }
  }
}
`

// unhurried is the limit of an Up with nothing planted in it: no hang waits it
// out, and a busy machine takes longer than the limit of a faulted one.
const unhurried = 30 * time.Second

// rig is the stack as it is before the Up under test, with its plan. limit is
// that Up's, short for a faulted one, as every hang is waited out.
func (c faultCase) rig(t *testing.T, limit time.Duration) (*upRig, host.Plan) {
	t.Helper()
	files := map[string]string{}
	if c.file {
		files["app/app.conf"] = "1"
	}
	r := newUpRig(t, c.recipe, files)
	r.timeout = unhurried
	r.up()
	r.vars["VERSION"] = "2"
	if c.file {
		r.write("app/app.conf", "2")
	}
	r.rollback, r.timeout = c.rollback, limit
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	return r, plan
}

// converged is what has to be true of a stack whose Up is said to have
// succeeded.
func (c faultCase) converged(r *upRig) error {
	plan, err := r.plan()
	if err != nil {
		return fmt.Errorf("plan: %w %s", err, detailOf(err))
	}
	for _, change := range plan.Changes {
		if change.Verb != host.VerbNone && change.Verb != host.VerbKeep {
			return fmt.Errorf("still to %s: %s %s", change.Verb, change.Resource.Kind, change.Resource.Name)
		}
	}
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	for _, container := range r.engine.sorted() {
		if strings.Contains(container.name, ".dill-previous") {
			return fmt.Errorf("%s is left", container.name)
		}
		if container.labels["dill.service"] == "" || container.labels["dill.managed"] != "true" {
			continue
		}
		if container.status != "running" {
			return fmt.Errorf("%s is %s", container.name, container.status)
		}
		if c.file && container.labels["dill.service"] == "web" && container.read != "2" {
			return fmt.Errorf("%s started with the old file", container.name)
		}
	}
	return nil
}

// mixed is what must not be after an Up with rollback that did not succeed: a
// stack that is not held for a person to settle, whose container runs on
// another version of the file than the one that is there.
func (c faultCase) mixed(r *upRig) error {
	if !c.file || !c.rollback {
		return nil
	}
	if _, err := r.plan(); err != nil {
		return nil // blocked or interrupted: a recover settles both
	}
	file, err := os.ReadFile(r.delivered("app.conf"))
	if err != nil {
		return err
	}
	if web := r.container("web"); web.status == "running" && web.read != string(file) {
		return fmt.Errorf("the container read %q and the file is %q, and nothing holds the stack", web.read, file)
	}
	return nil
}

// again is a second Up, doing first what Dill says a person has to do.
func (r *upRig) again() error {
	var last error
	for range 4 {
		plan, err := r.plan()
		if err == nil {
			var res host.Result
			if res, err = r.apply(plan, 0, ""); err == nil && res.Outcome == host.OutcomeSucceeded {
				return nil
			} else if err == nil {
				err = fmt.Errorf("outcome %s, reason %s", res.Outcome, res.Reason)
			}
		}
		last = err
		var refused *host.Error
		if !errors.As(err, &refused) {
			return err
		}
		switch refused.Reason {
		case host.ReasonStackBlocked:
			if _, err := r.h.Acknowledge(context.Background(), refused.BlockingRequestID); err != nil {
				return fmt.Errorf("acknowledge: %w", err)
			}
		case host.ReasonUpdateInterrupted:
			// Recovering may first want the earlier outcome acknowledged.
			err := r.recover()
			var blocked *host.Error
			if errors.As(err, &blocked) && blocked.Reason == host.ReasonStackBlocked {
				_, err = r.h.Acknowledge(context.Background(), blocked.BlockingRequestID)
			}
			if err != nil {
				return fmt.Errorf("recover: %w %s", err, detailOf(err))
			}
		default:
			_, after, found := strings.Cut(detailOf(err), "`dill job ")
			job, _, retry := strings.Cut(after, " --retry`")
			if !found || !retry {
				return fmt.Errorf("%w %s", err, detailOf(err))
			}
			if err := r.retry(job); err != nil {
				return fmt.Errorf("retry job %s: %w %s", job, err, detailOf(err))
			}
		}
	}
	return fmt.Errorf("still refused: %w %s", last, detailOf(last))
}

func (r *upRig) recover() error {
	request := r.request()
	request.Action, request.Recover = host.Recover, host.RecoverPrevious
	request.Rollback, request.Prune, request.Recipe = false, false, nil
	return r.run(request)
}

// retry runs a job again, as a person does who has checked what it changed.
func (r *upRig) retry(job string) error {
	request := r.request()
	request.Action, request.JobName, request.RetryJob = host.Job, job, true
	request.Rollback, request.Prune, request.Recipe.ShipBinds = false, false, false
	request.Timeout = 0 // a job has its own
	return r.run(request)
}

func (r *upRig) run(request host.Request) error {
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		return err
	}
	_, err = r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil)
	return err
}

// Whatever a single engine call of an Up does, the Up is not said to have
// succeeded when it did not, it ends, and another Up works or says what a
// person has to do.
func TestUpWithEveryEngineCallFaulted(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("applies once for each engine call")
	}
	// A faulted apply mostly waits, so more run at once than -parallel allows.
	slots := make(chan struct{}, 32)
	for name, c := range map[string]faultCase{
		"plain":    {recipe: faultPlain, file: true},
		"rollback": {recipe: faultRollback, rollback: true},
		// The same with a bound file that changes: it goes back with its container.
		"rollback file": {recipe: faultPlain, rollback: true, file: true},
		"snapshot":      {recipe: faultSnapshot},
		"jobs":          {recipe: faultJobs},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, plan := c.rig(t, unhurried)
			if res, err := r.apply(plan, 0, ""); err != nil || res.Outcome != host.OutcomeSucceeded {
				t.Fatal(err, detailOf(err), res)
			}
			calls := r.engine.calls
			log := r.engine.log[:calls]
			first := slices.IndexFunc(log, func(call string) bool {
				return strings.HasSuffix(call, "/stop") || strings.HasSuffix(call, "/start")
			})
			if first < 0 {
				t.Fatal("nothing changed: ", log)
			}
			// The request's Timeout has to end every read before the first change
			// to a container. A change, with the reads that are part of it, has a
			// deadline of its own, too long to sit through here: making the
			// network, reading a job's container back, keeping an image.
			unbounded := func(at int) bool {
				return at <= first && strings.HasPrefix(log[at-1], "GET ") &&
					!strings.HasSuffix(log[at-1], "/networks") &&
					!strings.HasSuffix(log[at-2], "/containers/create") &&
					!strings.HasSuffix(log[at], "/tag")
			}
			if err := c.converged(r); err != nil {
				t.Fatal(err)
			}
			faulted := func(t *testing.T, at int, how fault) {
				r, plan := c.rig(t, time.Second)
				res, err := r.apply(plan, at, how)
				what := r.engine.faulted
				if r.engine.overran != "" && unbounded(at) {
					t.Errorf("no limit on %q", what)
				}
				if err == nil && res.Outcome == host.OutcomeSucceeded {
					if err := c.converged(r); err != nil {
						t.Fatalf("succeeded with %q at %q: %v", how, what, err)
					}
					return
				}
				r.timeout = unhurried // nothing is faulted now
				if err := c.mixed(r); err != nil {
					t.Fatalf("after %q at %q (%s %s): %v", how, what, res.Outcome, res.Reason, err)
				}
				if err := r.again(); err != nil {
					t.Fatalf("after %q at %q (%s %s): a second Up: %v", how, what, res.Outcome, res.Reason, err)
				}
				if err := c.converged(r); err != nil {
					t.Fatalf("after %q at %q, the second Up: %v", how, what, err)
				}
			}
			var running sync.WaitGroup
			defer running.Wait()
			for _, how := range []fault{faultFail, faultHang, faultLost} {
				for at := 1; at <= calls; at++ {
					slots <- struct{}{}
					running.Go(func() {
						defer func() { <-slots }()
						t.Run(fmt.Sprintf("%s/%d", how, at), func(t *testing.T) { faulted(t, at, how) })
					})
				}
			}
		})
	}
}
