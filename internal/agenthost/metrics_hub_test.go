package agenthost

import (
	"context"
	"testing"
	"time"
)

// A viewer that opens a fast stream and closes it again neither moves nor
// delays the readings of a slower stream already open, as Brine's recorder
// is: each one keeps the schedule it joined with.
func TestAViewerDoesNotShiftAnotherStreamsSamples(t *testing.T) {
	var hub metricsHub
	read := func(context.Context) hostSample { return hostSample{at: time.Now()} }
	const interval = 200 * time.Millisecond
	recorder, leave := hub.join(interval, read)
	defer leave()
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
				for range viewer {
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
		if d := at.Sub(want); d < -interval/dueSoon-5*time.Millisecond || d > 60*time.Millisecond {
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
