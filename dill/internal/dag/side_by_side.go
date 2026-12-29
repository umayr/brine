package dag

import (
	"context"
	"fmt"
	"runtime/debug"

	logger "github.com/umayr/brine/dill/internal/log"
)

// SideBySide takes the n containers of a stop, down or probe in their order.
// With together it takes up to maxConcurrentStarts at once, and begins the i-th
// only once every earlier one that waits names has ended; without, one at a
// time.
//
// waits, begin and ended run on the caller's goroutine. begin returns what takes
// the i-th, or nil if it is left. Once ctx is over that is not run, and ended
// gets ctx's error. After ended returns true nothing more is begun, and what is
// under way is waited for.
func SideBySide(ctx context.Context, together bool, n int, waits func(i, j int) bool, begin func(i int) func() error, ended func(i int, err error) (stop bool)) {
	limit := 1
	if together {
		limit = maxConcurrentStarts
	}
	type end struct {
		i        int
		err      error
		panicked any
	}
	ends := make(chan end, limit)
	begun, over := make([]bool, n), make([]bool, n)
	ready := func(i int) bool {
		for j := range i {
			if !over[j] && waits(i, j) {
				return false
			}
		}
		return true
	}
	running, stopped := 0, false
	var panicked any
	for {
		for i := 0; i < n && !stopped && running < limit; i++ {
			if begun[i] || !ready(i) {
				continue
			}
			begun[i] = true
			do := begin(i)
			if do == nil {
				over[i] = true
				continue
			}
			if err := ctx.Err(); err != nil {
				over[i] = true
				stopped = ended(i, err)
				continue
			}
			running++
			go func() {
				e := end{i: i}
				defer func() {
					if e.panicked = recover(); e.panicked != nil {
						logger.Error("recovered a panic", "type", fmt.Sprintf("%T", e.panicked), "trace", string(debug.Stack()))
					}
					ends <- e
				}()
				e.err = do()
			}()
		}
		if running == 0 {
			break
		}
		e := <-ends
		running--
		over[e.i] = true
		if e.panicked != nil {
			panicked, stopped = e.panicked, true
			continue
		}
		stopped = ended(e.i, e.err) || stopped
	}
	// It is the caller's, as it would be had it run there.
	if panicked != nil {
		panic(panicked)
	}
}
