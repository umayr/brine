package web

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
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
	// What Brine's own engine answered, and whether it has yet.
	containers               []engine.ContainerInfo
	images                   []engine.ImageInfo
	containersErr, imagesErr error
	reading                  bool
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

// within runs a read and stops waiting for it when ctx ends.
func within[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := read(ctx)
		done <- answer{v, err}
	}()
	select {
	case a := <-done:
		return a.v, a.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// readLive asks Brine's own engine and the paired hosts in ages at once. A
// host's read newer than its age is used as it is (0: always read).
func (h *Handler) readLive(ctx context.Context, ages map[string]time.Duration, images bool) *liveRead {
	out := &liveRead{hosts: map[string]hostReading{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for id, age := range ages {
		// The page does not wait again for a host whose last read failed: the
		// read is started, and a later refresh has its answer.
		wait, stop := context.WithCancel(ctx)
		if h.hosts != nil && h.hosts.engines.failing(id) {
			stop()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer stop()
			on := h.readHost(wait, id, age)
			mu.Lock()
			defer mu.Unlock()
			out.hosts[id] = on
		}()
	}
	if h.agent != nil && h.agent.Engine() != nil {
		var imagesReading bool
		if images {
			wg.Add(1)
			go func() {
				defer wg.Done()
				out.images, out.imagesErr = within(ctx, h.agent.Engine().ListImages)
				imagesReading = overdue(ctx, out.imagesErr)
			}()
		}
		out.containers, out.containersErr = within(ctx, h.agent.Engine().ListContainers)
		out.reading = overdue(ctx, out.containersErr)
		wg.Wait()
		out.reading = out.reading || imagesReading
		local := hostReading{words: "not read"}
		switch {
		case out.containersErr == nil:
			local = hostReading{known: true, by: byStack(out.containers)}
		case overdue(ctx, out.containersErr):
			local = hostReading{words: "reading", reading: true}
		}
		mu.Lock()
		out.hosts[hostdeploy.LocalHost] = local
		mu.Unlock()
	}
	wg.Wait()
	return out
}
