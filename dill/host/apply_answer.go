package host

import (
	"context"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

var transport, answered = orchestrator.Transport, orchestrator.Answered

// retried repeats a read the engine did not answer, until the context ends: a
// restart of the engine in the middle of a wait is not an outcome yet. Before
// the first change a failed read ends the request at once.
func retried[T any](a *applyRun, ctx context.Context, read func() (T, error)) (T, error) {
	for {
		v, err := read()
		if err == nil || !transport(err) || ctx.Err() != nil || !a.mayRetry() {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(readRetryInterval):
		}
	}
}

// mayRetry says whether a read that was not answered may be tried again: only
// once the request runs, and only until the request's timeout has passed since
// it started, whatever context the read was made on.
func (a *applyRun) mayRetry() bool {
	var ok bool
	a.with(func() { ok = a.started && time.Now().Before(a.readUntil) })
	return ok
}
