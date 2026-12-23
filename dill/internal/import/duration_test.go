package importer

import (
	"testing"
	"time"
)

func TestDurationsReadAsAPersonWritesThem(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Second: "5.s", 90 * time.Second: "90.s", 2 * time.Minute: "2.min", time.Hour: "1.h",
		1500 * time.Millisecond: "1500.ms", 1500 * time.Microsecond: "1500.us", 1: "1.ns",
	} {
		if got := pklDuration(d); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}
