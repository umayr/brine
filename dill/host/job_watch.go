package host

import (
	"context"
	"encoding/json"
	"errors"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	logger "github.com/umayr/brine/dill/internal/log"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Variables so that tests need not sit through them.
var (
	// jobRescan is how often the records, and a container that runs, are looked
	// at without being told of anything.
	jobRescan = 30 * time.Second
	// jobLook is how often a run that waits for a service or for its stack is.
	jobLook = 2 * time.Second
	// An engine that does not answer is asked again after a pause that grows.
	jobRetryFirst = time.Second
	jobRetryMax   = 30 * time.Second
)

// jobHook, if set, is called at named points of starting and ending a run. It
// is for tests.
var jobHook func(point string)

func atJobPoint(point string) {
	if jobHook != nil {
		jobHook(point)
	}
}

// runSignal tells those who watch that the records of runs have changed.
type runSignal struct {
	mu   sync.Mutex
	told chan struct{}
}

// wait is closed by the next send. Taken before the records are read, nothing
// sent since is missed.
func (s *runSignal) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.told == nil {
		s.told = make(chan struct{})
	}
	return s.told
}

func (s *runSignal) send() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.told != nil {
		close(s.told)
		s.told = nil
	}
}

// backoff is the growing pause between tries. Zero is before the first.
type backoff time.Duration

func (b *backoff) next() time.Duration {
	*b = backoff(min(max(jobRetryFirst, 2*time.Duration(*b)), jobRetryMax))
	return time.Duration(*b)
}

// pause waits for d, and reports false when ctx ended first.
func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// jobWatcher is one call of WatchJobs.
type jobWatcher struct {
	h                  *Host
	engine             orchestrator.Engine
	engineID, daemonID string
	stop               context.CancelFunc
	panicked           atomic.Bool
}

// watchedRun names a run that has not ended.
type watchedRun struct{ stack, job, id string }

// WatchJobs brings every run of the records of this host's engine to its end:
// it starts those that wait, once what they wait for allows, records how each
// ended and keeps what it wrote. It runs until ctx ends, and then returns
// [ReasonCancelled] or [ReasonTimeout]. One watcher works on a state folder and
// engine at a time, and another call waits for its turn. An engine that does not
// answer is waited for.
func (h *Host) WatchJobs(ctx context.Context) error {
	w := &jobWatcher{h: h}
	var silent backoff
	for w.engine == nil {
		if err := w.connect(ctx); err != nil && !pause(ctx, silent.next()) {
			return contextError(ctx)
		}
	}
	defer w.engine.Close()
	for {
		lock, err := h.state.TryLockJobWatch(w.engineID)
		if err == nil {
			defer lock.Release()
			break
		}
		if !errors.Is(err, coordination.ErrStackBusy) {
			return journalError(err)
		}
		if !pause(ctx, jobLook) {
			return contextError(ctx)
		}
	}
	w.watch(ctx)
	if w.panicked.Load() {
		return &Error{Reason: ReasonInternal}
	}
	return contextError(ctx)
}

// connect opens the watcher's connection, which every run shares, and asks which
// engine it is.
func (w *jobWatcher) connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, jobReadTimeout)
	defer cancel()
	engine, err := w.h.connect(ctx)
	if err != nil {
		return err
	}
	if w.engineID, w.daemonID, err = w.h.identifyDaemon(ctx, engine); err != nil {
		engine.Close()
		return err
	}
	w.engine = engine
	return nil
}

// watch follows each run that has not ended, until ctx ends.
func (w *jobWatcher) watch(ctx context.Context) {
	ctx, w.stop = context.WithCancel(ctx)
	var runs sync.WaitGroup
	defer runs.Wait()
	defer w.stop()
	var followed sync.Map
	damaged := map[string]bool{}
	for ctx.Err() == nil {
		told := w.h.runs.wait()
		for _, run := range w.openRuns(damaged) {
			if _, ok := followed.LoadOrStore(run, true); !ok {
				runs.Go(func() {
					defer followed.Delete(run)
					defer w.recovered()
					w.follow(ctx, run)
				})
			}
		}
		timer := time.NewTimer(jobRescan)
		select {
		case <-ctx.Done():
		case <-told:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// recovered ends the watcher after a panic in one of its goroutines. The value
// is neither kept nor logged: it can hold configuration.
func (w *jobWatcher) recovered() {
	if value := recover(); value != nil {
		logger.Error("recovered a panic while watching jobs", "trace", string(debug.Stack()))
		w.panicked.Store(true)
		w.stop()
	}
}

// openRuns reads the records of every stack of the engine. A file that cannot be
// read is logged once and left alone.
func (w *jobWatcher) openRuns(damaged map[string]bool) []watchedRun {
	bad := func(name string) {
		if !damaged[name] {
			damaged[name] = true
			logger.Warn("records of jobs cannot be read: their runs are not watched", "name", name)
		}
	}
	names, err := w.h.state.JobFiles()
	if err != nil {
		bad("(the state folder)")
		return nil
	}
	var out []watchedRun
	for _, name := range names {
		data, err := w.h.state.ReadJobFile(name)
		if err == nil && data == nil {
			continue
		}
		var of struct{ Engine, Stack string }
		if err != nil || json.Unmarshal(data, &of) != nil || of.Engine == "" {
			bad(name)
			continue
		}
		if of.Engine != w.engineID {
			continue
		}
		file, err := w.h.readJobs(w.engineID, of.Stack)
		if err != nil {
			bad(name)
			continue
		}
		for job, notes := range file.Jobs {
			for _, run := range notes.Runs {
				if !run.State.Ended() {
					out = append(out, watchedRun{of.Stack, job, run.ID})
				}
			}
		}
	}
	return out
}
