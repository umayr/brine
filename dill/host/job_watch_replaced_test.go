//go:build linux || darwin

package host_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// prepare has two attempts, and report follows it.
const replacedRecipe = `amends "../dill.pkl"
engine = "docker"
jobs {
  ["prepare"] { image = "busybox"; command { "true" }; attempts = 2; dependsOn { "db" } }
  ["report"] { image = "busybox"; command { "true" }; trigger = "manual"; afterJobs { "prepare" }; dependsOn { "db" } }
}
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`

// endByThemselves has the job containers end shortly after they start: the first
// attempt of prepare fails, and everything else succeeds.
func (r *upRig) endByThemselves() {
	r.set(func(e *upEngine) {
		e.logs = "done\n"
		e.started = func(c *upContainer) {
			if c.labels["dill.job-stack"] == "" {
				return
			}
			attempt := c.starts
			go func() {
				time.Sleep(5 * time.Millisecond)
				r.set(func(e *upEngine) {
					if c.status != "running" || c.starts != attempt {
						return
					}
					code := 0
					if c.name == jobContainer("prepare") && attempt == 1 {
						code = 1
					}
					c.status, c.end, c.finishedAt = "exited", &upEnd{code: code}, e.now()
				})
			}()
		}
	})
}

// replacement is a scenario whose first watcher is ended at some point.
type replacement struct {
	recipe string
	setUp  func(*upRig)
	check  func(*testing.T, *upRig)
	jobs   []string
}

var replacements = map[string]replacement{
	"attempts and a follower": {recipe: replacedRecipe, jobs: []string{"prepare", "report"},
		setUp: (*upRig).endByThemselves,
		check: func(t *testing.T, r *upRig) {
			for job, attempts := range map[string]int{"prepare": 2, "report": 1} {
				run := r.latest(job)
				if run.State != host.JobRunSucceeded || run.Attempt != attempts || run.Log != host.JobLogKept || r.logOf(job, run) != "done" {
					t.Errorf("%s: %+v", job, run)
				}
				if starts := r.job(job).starts; starts != attempts {
					t.Errorf("%s was started %d times", job, starts)
				}
			}
		}},
	"a timeout": {recipe: fmt.Sprintf(watchRecipe, "timeout = 60.s"), jobs: []string{"report"},
		setUp: func(r *upRig) {
			r.set(func(e *upEngine) {
				e.logs, e.realTime = "done\n", true
				e.started = func(c *upContainer) {
					if c.labels["dill.job-stack"] != "" {
						c.startedAt = time.Now().Add(-59950 * time.Millisecond).UTC().Format(time.RFC3339Nano)
					}
				}
			})
		},
		check: func(t *testing.T, r *upRig) {
			run := r.latest("report")
			if run.State != host.JobRunFailed || run.Reason != host.ReasonTimeout || run.Log != host.JobLogKept || r.job("report").starts != 1 {
				t.Errorf("%+v, %d starts", run, r.job("report").starts)
			}
		}},
}

func (s replacement) rig(t *testing.T) *upRig {
	t.Helper()
	r := startRig(t, s.recipe)
	s.setUp(r)
	r.startJob()
	return r
}

func (s replacement) over(r *upRig) bool {
	for _, job := range s.jobs {
		if !r.latest(job).State.Ended() {
			return false
		}
	}
	return true
}

// replace watches until cut ends the first watcher, or all runs end without it,
// and then with a new Host on the same state folder.
func (s replacement) replace(t *testing.T, r *upRig, arm func(cut context.CancelFunc), disarm func()) (reached bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	arm(cancel)
	over := make(chan error, 1)
	go func() { over <- r.h.WatchJobs(ctx) }()
	eventually(t, "the first watcher is ended, or done", func() bool { return ctx.Err() != nil || s.over(r) })
	reached = ctx.Err() != nil
	cancel()
	select {
	case <-over:
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher did not end")
	}
	disarm()
	h, err := host.Open(context.Background(), r.options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	stop := watchJobs(t, h)
	eventually(t, "the runs end", func() bool { return s.over(r) })
	stop()
	s.check(t, r)
	return reached
}

// The hook is one for all, so this test runs alone.
func TestAJobWatcherIsReplacedAfterAnyWrite(t *testing.T) {
	defer host.SetJobHook(nil)
	for name, s := range replacements {
		for at := 1; ; at++ {
			var reached bool
			var point string
			if !t.Run(fmt.Sprintf("%s/%d", name, at), func(t *testing.T) {
				r := s.rig(t)
				var hits atomic.Int32
				reached = s.replace(t, r, func(cut context.CancelFunc) {
					host.SetJobHook(func(p string) {
						if int(hits.Add(1)) == at {
							point = p
							cut()
							runtime.Goexit() // as the process ending does
						}
					})
				}, func() { host.SetJobHook(nil) })
				if reached {
					t.Log("ended at", point)
				}
			}) || !reached {
				break
			}
		}
	}
}

// Ended at each of its calls to the engine, one that arrives and one that does
// not.
func TestAJobWatcherIsReplacedAtAnyCall(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("watches once for each engine call")
	}
	for name, s := range replacements {
		for _, arrives := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/arrives_%v", name, arrives), func(t *testing.T) {
				t.Parallel()
				one := func(t *testing.T, at int) (reached bool) {
					r := s.rig(t)
					var mu sync.Mutex
					calls, drop := 0, false
					return s.replace(t, r, func(cut context.CancelFunc) {
						r.set(func(e *upEngine) {
							e.arrives = func(string, string) {
								mu.Lock()
								defer mu.Unlock()
								if calls++; calls == at {
									drop = !arrives
									cut()
								}
							}
							e.breaks = func(string, string) fault {
								mu.Lock()
								defer mu.Unlock()
								if drop {
									drop = false
									return faultHang
								}
								return ""
							}
						})
						// What the runs are waiting for before the first call.
					}, func() {
						r.set(func(e *upEngine) { e.breaks = nil })
					})
				}
				for at := 1; ; at++ {
					var reached bool
					if !t.Run(fmt.Sprint(at), func(t *testing.T) { reached = one(t, at) }) || !reached {
						break
					}
				}
			})
		}
	}
}

// A run that is stopped while it is being started is stopped all the same,
// whether or not whoever starts it lives to record it.
func TestAStopWhileARunIsStarted(t *testing.T) {
	defer host.SetJobHook(nil)
	for _, point := range []string{"starting", "started"} {
		for _, dies := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dies_%v", point, dies), func(t *testing.T) {
				r := watchRig(t, "")
				r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
				r.startJob()
				r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var once atomic.Bool
				host.SetJobHook(func(at string) {
					if at != point || !once.CompareAndSwap(false, true) {
						return
					}
					if err := r.stopRun("report"); err != nil {
						t.Error(err)
					}
					if run := r.latest("report"); run.State != host.JobRunWaiting {
						t.Errorf("%+v", run)
					}
					if dies {
						cancel()
						runtime.Goexit()
					}
				})
				defer host.SetJobHook(nil)
				over := make(chan error, 1)
				go func() { over <- r.h.WatchJobs(ctx) }()
				if dies {
					<-over
					defer r.watchJobs()()
				}
				run := r.ran("report")
				if run.State != host.JobRunStopped || run.StoppedBy != "made-up person" {
					t.Fatalf("%+v", run)
				}
				// Not started if nobody was left to, and stopped if it was.
				starts, status := r.job("report").starts, r.job("report").status
				if status == "running" || starts > 1 || !dies && starts != 1 || dies && point == "starting" && starts != 0 {
					t.Fatal(starts, status)
				}
				if !dies {
					cancel()
					<-over
				}
			})
		}
	}
}

// Nothing of a watcher is left once its context ends, whatever its runs do. It
// counts every goroutine, so it runs alone.
func TestNoGoroutineOutlivesAJobWatcher(t *testing.T) {
	r := startRig(t, startChainRecipe)
	r.startJob()
	settled := func() int {
		n := 0
		eventually(t, "the goroutines settle", func() bool {
			n = runtime.NumGoroutine()
			time.Sleep(50 * time.Millisecond)
			return runtime.NumGoroutine() == n
		})
		return n
	}
	before := settled()
	// One runs, and two wait.
	stop := r.watchJobs()
	r.runs("prepare", 1)
	time.Sleep(50 * time.Millisecond)
	second := r.watchJobs()
	second()
	stop()
	left := func() string {
		stacks := make([]byte, 1<<20)
		return string(stacks[:runtime.Stack(stacks, true)])
	}
	if all := left(); strings.Contains(all, "jobWatcher") || strings.Contains(all, "WatchJobs") {
		t.Fatal(all)
	}
	eventually(t, "the connections close", func() bool { return runtime.NumGoroutine() <= before })
}

// A start that was not recorded counts, whatever became of the service since:
// the run is not failed while its container runs.
func TestAnUnrecordedStartCountsWhateverTheServiceDoesSince(t *testing.T) {
	defer host.SetJobHook(nil)
	for _, then := range []string{"starting", "unhealthy", "blocked"} {
		t.Run(then, func(t *testing.T) {
			r := watchRig(t, "")
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
			r.startJob()
			r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			host.SetJobHook(func(at string) {
				if at == "started" {
					cancel()
					runtime.Goexit()
				}
			})
			over := make(chan error, 1)
			go func() { over <- r.h.WatchJobs(ctx) }()
			<-over
			host.SetJobHook(nil)
			if then == "blocked" {
				if _, err := r.h.BlockStack("app", newID()); err != nil {
					t.Fatal(err)
				}
			} else {
				r.set(func(e *upEngine) { e.health = func(*upContainer) string { return then } })
			}
			r.watchJobs()
			r.runs("report", 1)
			r.finish("report", 0, false)
			if run := r.ran("report"); run.State != host.JobRunSucceeded || r.job("report").starts != 1 {
				t.Fatalf("%+v", run)
			}
		})
	}
}
