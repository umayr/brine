package agenthost

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A viewer that opens a fast stream and closes it again neither moves nor
// delays the readings of a slower stream already open, as Brine's recorder
// is: each one keeps the schedule it joined with.
func TestAViewerDoesNotShiftAnotherStreamsSamples(t *testing.T) {
	t.Parallel()
	synctest.Test(t, viewerBesideRecorder)
}

func viewerBesideRecorder(t *testing.T) {
	var hub metricsHub
	read := func(context.Context) hostSample { return hostSample{at: time.Now()} }
	const interval = 200 * time.Millisecond
	recorder, leave := hub.join(interval, read)
	defer leave()
	done := make(chan struct{})
	defer close(done)
	start := time.Now()
	var got []time.Time
	viewerJoined, viewerLeft := false, false
	var leaveViewer func()
	for time.Since(start) < 1500*time.Millisecond {
		select {
		case s := <-recorder:
			got = append(got, s.at)
		case <-time.After(10 * time.Millisecond):
		}
		switch since := time.Since(start); {
		case !viewerJoined && since > 70*time.Millisecond:
			viewer, l := hub.join(20*time.Millisecond, read)
			leaveViewer, viewerJoined = l, true
			go func() {
				for {
					select {
					case <-viewer:
					case <-done:
						return
					}
				}
			}()
		case viewerJoined && !viewerLeft && since > 530*time.Millisecond:
			leaveViewer()
			viewerLeft = true
		}
	}
	if len(got) < 6 {
		t.Fatalf("only %d readings", len(got))
	}
	for i, at := range got {
		// Each reading is on the recorder's own schedule from when it joined.
		want := start.Add(time.Duration(i) * interval)
		if d := at.Sub(want); d < -interval/dueSoon || d > 0 {
			t.Fatalf("reading %d at %v, due at %v (off by %v); all: %v", i, at.Sub(start), want.Sub(start), d, offsets(got, start))
		}
	}
}

func offsets(times []time.Time, start time.Time) []time.Duration {
	var out []time.Duration
	for _, t := range times {
		out = append(out, t.Sub(start).Round(time.Millisecond))
	}
	return out
}

// A reading the hub sends a little early is never one the stream then drops:
// that would put it off a whole interval.
func TestDueSoonStaysInsideTheDropFilter(t *testing.T) {
	t.Parallel()
	for _, interval := range []time.Duration{minMetricsInterval, defaultMetricsInterval, time.Minute, maxMetricsInterval} {
		// The earliest the hub sends after a reading that came on time, with
		// some scheduling delay on the one before.
		earliest := interval - interval/dueSoon - 50*time.Millisecond
		if tooSoon(earliest, interval) {
			t.Errorf("at %v a reading %v after the last is sent and then dropped", interval, earliest)
		}
	}
}

// A reading that takes longer than the interval does not make the hub read
// again at once: it waits for the next reading due after it ended.
// The clock is the test's own, so a busy machine does not change the gaps.
func TestASlowReadIsNotFollowedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var hub metricsHub
		var reads []time.Time
		var mu sync.Mutex
		read := func(context.Context) hostSample {
			at := time.Now()
			time.Sleep(130 * time.Millisecond) // longer than the interval
			mu.Lock()
			reads = append(reads, at)
			mu.Unlock()
			return hostSample{at: at}
		}
		samples, leave := hub.join(100*time.Millisecond, read)
		for range 3 {
			<-samples
		}
		leave()
		mu.Lock()
		defer mu.Unlock()
		for i := 1; i < len(reads); i++ {
			// Each read ends 130 ms after it starts; the next is due on the
			// stream's 100 ms grid after that, so there is always some idle time.
			if gap := reads[i].Sub(reads[i-1]); gap < 140*time.Millisecond {
				t.Fatalf("read %d began %v after the one before, which took 130 ms", i, gap)
			}
		}
	})
}
