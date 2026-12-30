package agenthost

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/dill/host"
)

// Variables so that tests need not sit through them.
var (
	watchRetryFirst = time.Second
	watchRetryMax   = time.Minute
)

// watchJobs has Dill follow the runs of jobs until ctx ends: without that a run
// stays as it is, and a container runs on past its timeout. A watcher that ends
// by itself is started again after a pause that grows.
func watchJobs(ctx context.Context, deployer Deployer, logf func(string, ...any)) {
	var delay time.Duration
	logged := ""
	for ctx.Err() == nil {
		began := time.Now()
		err := deployer.WatchJobs(ctx)
		if ctx.Err() != nil {
			return
		}
		// One that had worked for a while begins anew.
		if time.Since(began) > watchRetryMax {
			delay, logged = 0, ""
		}
		delay = min(max(watchRetryFirst, 2*delay), watchRetryMax)
		if why := watchFailure(err); why != logged {
			logged = why
			logf("the runs of jobs are not followed for now, and this is tried again: %s", why)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// watchFailure says why a watcher ended, without a value: Dill's errors name a
// reason and hold none, and another error could.
func watchFailure(err error) string {
	if failure, ok := errors.AsType[*host.Error](err); ok {
		return failure.Error()
	}
	if err == nil {
		return "it ended"
	}
	return "an unexpected error"
}
