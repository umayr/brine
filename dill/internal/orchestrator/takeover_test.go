package orchestrator

import (
	"testing"
	"time"
)

// A container's own stop time is neither cut nor made up.
func TestStopGrace(t *testing.T) {
	for _, test := range []struct {
		set  *int
		want time.Duration
	}{
		{nil, 10 * time.Second},
		{new(0), 0},
		{new(900), 15 * time.Minute},
		{new(-1), NoStopLimit},
	} {
		if got := stopGrace(test.set); got != test.want {
			t.Errorf("%v: %s, want %s", test.set, got, test.want)
		}
	}
}
