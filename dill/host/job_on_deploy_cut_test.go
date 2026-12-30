//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// stoppingRig is a stack whose next update stops a running job that was agreed
// to.
func stoppingRig(t *testing.T) (r *upRig, run string, request host.Request, plan host.Plan) {
	t.Helper()
	r = onDeployRig(t, "ask")
	run = r.startJob()
	r.vars["VERSION"] = "2"
	request = r.request()
	return r, run, request, r.planOf(request)
}

// updated plans and applies the update again until it has gone through.
func (r *upRig) updated(run string, say string) {
	r.t.Helper()
	request := r.request()
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		r.t.Fatal(say, ": plan: ", err, detailOf(err))
	}
	if _, res, err := r.applyStopping(request, plan, run); err != nil {
		r.t.Fatal(say, ": again: ", err, detailOf(err), res)
	}
	if now := r.container("db"); now.image != "busybox:2" || now.status != "running" {
		r.t.Fatalf("%s: %+v", say, now)
	}
}

// The process ends at each point of a stop. What had begun is seen through by the
// watcher, or else by the next request, and the run ends once, as stopped.
func TestAStopForARequestCutShort(t *testing.T) {
	// Not parallel: the hooks are the process's.
	for _, point := range []string{"started", "told", "stopped", "logged", "recorded"} {
		for _, watched := range []bool{false, true} {
			t.Run(point+map[bool]string{true: "/watched", false: "/the next request"}[watched], func(t *testing.T) {
				r, run, request, plan := stoppingRig(t)
				db := r.container("db")
				reached := false
				end := func(at string) {
					if at == point {
						reached = true
						runtime.Goexit() // as the process ending does
					}
				}
				defer host.SetApplyHook(nil)
				defer host.SetJobHook(nil)
				host.SetApplyHook(end)
				host.SetJobHook(end)
				id := newID()
				var over sync.WaitGroup
				over.Go(func() {
					r.h.Apply(context.Background(), host.ApplyRequest{RequestID: id, Request: request, Digest: plan.Digest, StopRuns: []string{run}}, nil)
				})
				over.Wait()
				host.SetApplyHook(nil)
				host.SetJobHook(nil)
				if !reached {
					t.Fatal("never reached")
				}
				if r.container("db").id != db.id {
					t.Fatal("changed before the run had ended")
				}
				told := point != "started"
				if got := r.latest("report"); (got.StoppedByDeploy == id) != told || got.ReplacementDue != told || got.State.Ended() != (point == "recorded") {
					t.Fatalf("%+v", got)
				}
				if res, err := r.h.Status(context.Background(), id); err != nil {
					t.Fatal(err)
				} else if res.Outcome == host.OutcomeUnknown {
					if _, err := r.h.Acknowledge(context.Background(), id); err != nil {
						t.Fatal(err)
					}
				}
				if watched && told {
					stop := r.watchJobs()
					r.ran("report")
					stop()
					r.stoppedBy(id, true)
				}
				r.updated(run, point)
				if told {
					r.stoppedBy(id, true)
					return
				}
				if got := r.latest("report"); got.State != host.JobRunStopped || !got.ReplacementDue {
					t.Fatalf("%+v", got)
				}
			})
		}
	}
}

// A watcher beside the request records the same one end.
func TestAStopForARequestBesideAWatcher(t *testing.T) {
	t.Parallel()
	r, run, request, plan := stoppingRig(t)
	r.watchJobs()
	id, res, err := r.applyStopping(request, plan, run)
	if err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	r.stoppedBy(id, true)
}

func TestAStopForARequestWithEveryEngineCallFaulted(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("applies once for each engine call")
	}
	r, run, request, plan := stoppingRig(t)
	r.engine.arm(0, "")
	if _, res, err := r.applyStopping(request, plan, run); err != nil {
		t.Fatal(err, detailOf(err), res)
	}
	r.engine.mu.Lock()
	calls := r.engine.calls
	r.engine.mu.Unlock()

	faulted := func(t *testing.T, at int, how fault) {
		r, run, request, plan := stoppingRig(t)
		db := r.container("db")
		r.engine.arm(at, how)
		id, res, err := r.applyStopping(request, plan, run)
		r.engine.mu.Lock()
		r.engine.at = 0
		what := r.engine.faulted
		r.engine.mu.Unlock()
		say := fmt.Sprintf("after %q at %q (%s %s %v)", how, what, res.Outcome, res.Reason, detailOf(err))
		got := r.latest("report")
		told := got.StoppedByDeploy == id
		switch {
		case told != got.ReplacementDue:
			t.Fatalf("%s: %+v", say, got)
		case got.State.Ended() && (got.State != host.JobRunStopped || !told):
			t.Fatalf("%s: %+v", say, got)
		case r.container("db").id != db.id && got.State != host.JobRunStopped:
			t.Fatalf("%s: changed beside a run: %+v", say, got)
		}
		if res.Outcome == host.OutcomeUnknown {
			if _, err := r.h.Acknowledge(context.Background(), id); err != nil {
				t.Fatal(say, err)
			}
		}
		if told {
			stop := r.watchJobs()
			r.ran("report")
			stop()
			r.stoppedBy(id, true)
		}
		if now := r.container("db"); now.image != "busybox:2" || now.status != "running" {
			r.updated(run, say)
		}
		if got := r.latest("report"); got.State != host.JobRunStopped || !got.ReplacementDue {
			t.Fatalf("%s: %+v", say, got)
		}
	}
	// A faulted apply mostly waits, so more run at once than -parallel allows.
	slots := make(chan struct{}, 16)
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
}

// withoutRuns is the records with none of their jobs.
func withoutRuns(t *testing.T, records string) []byte {
	t.Helper()
	var file map[string]any
	if err := json.Unmarshal([]byte(records), &file); err != nil {
		t.Fatal(err)
	}
	file["jobs"] = map[string]any{}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A recover that puts back a needed service's files and starts it again is held
// by a run as an update is.
func TestOnDeployAgainstARecover(t *testing.T) {
	// Not parallel: the hook is the process's.
	for _, onDeploy := range []string{"ask", "restart", "wait"} {
		t.Run(onDeploy, func(t *testing.T) {
			r := onDeployRig(t, onDeploy)
			run := r.startJob()
			kept, err := r.h.KeptJobs("app")
			if err != nil {
				t.Fatal(err)
			}
			// The update is cut off while the run is out of its sight.
			if err := r.h.WriteKeptJobs("app", withoutRuns(t, kept)); err != nil {
				t.Fatal(err)
			}
			r.write("app/app.conf", "two")
			r.rollback = true
			plan := r.planOf(r.request())
			defer host.SetApplyHook(nil)
			host.SetApplyHook(func(at string) {
				if at == "shipped" {
					panic(at)
				}
			})
			res, _ := r.apply(plan, 0, "")
			host.SetApplyHook(nil)
			if res.Outcome != host.OutcomeUnknown {
				t.Fatal(res.Outcome)
			}
			if _, err := r.h.Acknowledge(context.Background(), res.RequestID); err != nil {
				t.Fatal(err)
			}
			if err := r.h.WriteKeptJobs("app", []byte(kept)); err != nil {
				t.Fatal(err)
			}

			request := host.Request{Action: host.Recover, Stack: "app", Recover: host.RecoverPrevious, Timeout: r.timeout}
			recovery := r.planOf(request)
			if len(recovery.Runs) != 1 || recovery.Runs[0].Run != run || len(recovery.Runs[0].About) != 1 || recovery.Runs[0].About[0].Service != "db" {
				t.Fatalf("%+v", recovery.Runs)
			}
			var stop []string
			if onDeploy != "restart" {
				r.declined(request, recovery)
				stop = []string{run}
				if onDeploy == "wait" {
					r.declined(request, recovery, stop...)
					return
				}
			}
			id, res, err := r.applyStopping(request, recovery, stop...)
			if err != nil {
				t.Fatal(err, detailOf(err), res)
			}
			r.stoppedBy(id, true)
		})
	}
}
