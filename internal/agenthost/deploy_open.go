package agenthost

import (
	"context"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// KeepOpen opens Dill's host package and hands the agent its Deploying once it
// has, retrying for as long as the engine does not answer: host.Open fails when
// the engine has not answered in 10 seconds, and the agent must stay connected
// to Brine meanwhile, so it runs beside the connection and not before it. It
// then follows the runs of jobs, and returns only when ctx has ended and that
// is over, so that the agent can wait for it before it closes Dill's.
//
// It opens nothing until the host allows deploying. Opening leaves a marker on
// the engine that makes a hand-run dill use the agent's folder, which only root
// can, so a read-only host must not open it. Access can become deploy while the
// agent runs, when Brine accepts a new join command, so it is checked again
// every accessPoll. Access that falls back to read-only afterwards does not
// close it: the marker stays until the agent restarts, and the link still
// refuses every call that needs deploy access.
//
// openRetry is the first wait between tries. Tests shorten both.
var (
	openRetry  = time.Second
	accessPoll = time.Second
)

func KeepOpen(ctx context.Context, service *Service, open func(context.Context) (*Deploying, error), logf func(string, ...any)) {
	for service.Access() != agentapi.Access_ACCESS_DEPLOY {
		select {
		case <-ctx.Done():
			return
		case <-time.After(accessPoll):
		}
	}
	delay := openRetry
	for {
		deploying, err := open(ctx)
		if err == nil {
			service.EnableDeploy(deploying)
			logf("deploying is available")
			watchJobs(ctx, deploying.Deployer, logf)
			return
		}
		if ctx.Err() != nil {
			return
		}
		// Dill's errors name a reason and never hold a value.
		logf("deploying is not available yet: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Minute)
	}
}
