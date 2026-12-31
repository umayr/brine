package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The Dashboard, Stacks and Hosts show at once what Brine knows without asking
// a host. The first time a page asks, the live answers get liveWait; what has
// not answered is drawn as "reading", never as fine and never as a problem, and
// the page asks once more, waiting for all of it.

// liveWait is how long a page's first read waits for live answers.
const liveWait = 500 * time.Millisecond

// waitHeader is set to "all" by a page that already shows something.
const waitHeader = "X-Brine-Wait"

func liveContext(r *http.Request) (context.Context, context.CancelFunc) {
	if r.Header.Get(waitHeader) == "all" {
		return r.Context(), func() {}
	}
	return context.WithTimeout(r.Context(), liveWait)
}

// overdue is whether a read failed only because the page stopped waiting.
func overdue(ctx context.Context, err error) bool {
	return err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// liveRead is one request's answers from the hosts, all asked together.
type liveRead struct {
	// hosts has each host that was read; Brine's own is hostdeploy.LocalHost.
	hosts map[string]hostReading
	// What this machine's read gave, and whether it has answered yet. Its rows are
	// of an earlier read, if any, when containersErr is set.
	local         fleet.Reading
	containersErr error
	reading       bool
}

type liveKey struct{}

// liveOf is the request's read, or nil.
func liveOf(ctx context.Context) *liveRead {
	read, _ := ctx.Value(liveKey{}).(*liveRead)
	return read
}

func withLive(r *http.Request, read *liveRead) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), liveKey{}, read))
}

// readLive asks Brine's own engine and the paired hosts in ages at once. A
// host's read newer than its age is used as it is (0: always read).
func (h *stackPages) readLive(ctx context.Context, ages map[string]time.Duration) *liveRead {
	out := &liveRead{hosts: map[string]hostReading{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	// A held person's page asks only the hosts their stacks are on.
	held := auth.Held(ctx)
	var theirs map[string]map[string]bool
	if held {
		theirs = h.theirNames(ctx)
		ages = maps.Clone(ages)
		maps.DeleteFunc(ages, func(id string, _ time.Duration) bool { return len(theirs[id]) == 0 })
	}
	for id, age := range ages {
		// The page does not wait again for a host whose last read failed: the
		// read is started, and a later refresh has its answer.
		wait, stop := context.WithCancel(ctx)
		if h.fleet != nil && h.fleet.engines.Failing(id) {
			stop()
		}
		wg.Go(func() {
			defer stop()
			on := h.readHost(wait, id, age)
			mu.Lock()
			defer mu.Unlock()
			out.hosts[id] = on
		})
	}
	out.local, out.containersErr = h.engines.ReadContainers(ctx, hostdeploy.LocalHost)
	out.reading = overdue(ctx, out.containersErr)
	local := hostReading{words: "not read"}
	switch {
	case out.containersErr == nil:
		local = hostReading{known: true, by: byStack(out.local.Containers)}
	case overdue(ctx, out.containersErr):
		local = hostReading{words: "reading", reading: true}
	}
	mu.Lock()
	out.hosts[hostdeploy.LocalHost] = local
	mu.Unlock()
	wg.Wait()
	if held {
		names := theirs[hostdeploy.LocalHost]
		for id, on := range out.hosts {
			out.hosts[id] = theirReading(theirs[id], on)
		}
		out.local.Containers = theirContainers(names, out.local.Containers)
		if len(names) == 0 {
			out.local, out.containersErr, out.reading = fleet.Reading{}, nil, false
		}
	}
	return out
}
