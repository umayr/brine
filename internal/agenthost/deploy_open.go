package agenthost

import (
	"context"
	"time"
)

// KeepOpen opens Dill's host package and hands the agent its Deploying once it
// has, retrying for as long as the engine does not answer: host.Open fails when
// the engine has not answered in 10 seconds, and the agent must stay connected
// to Brine meanwhile, so it runs beside the connection and not before it.
// openRetry is the first wait between tries. Tests shorten it.
var openRetry = time.Second

func KeepOpen(ctx context.Context, service *Service, open func(context.Context) (*Deploying, error), logf func(string, ...any)) {
	delay := openRetry
	for {
		deploying, err := open(ctx)
		if err == nil {
			service.EnableDeploy(deploying)
			logf("deploying is available")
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
