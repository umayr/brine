package host

import (
	"runtime"
	"testing"
	"time"
)

// An Apply can end before the goroutine that delivers its events first runs.
func TestEmitterClosedAtOnce(t *testing.T) {
	// With one processor, close runs before the new goroutine does.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for range 100 {
		var got []uint64
		e := newEmitter("id", func(event Event) { got = append(got, event.Seq) })
		e.emit(EventOperationFinished, nil, "", "", "")
		closed := make(chan struct{})
		go func() {
			e.close()
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("close did not return")
		}
		if len(got) != 1 || got[0] != 1 {
			t.Fatal("events:", got)
		}
	}
}
