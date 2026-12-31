package config

import (
	"reflect"
	"slices"
	"testing"
)

// With no default on, nothing of the recipe is touched: it plans as before.
func TestNoHostDefaultsChangeNothing(t *testing.T) {
	cfg := &DillConfig{Services: map[string]*Service{"web": {Image: "busybox"}}, Jobs: map[string]*Job{"seed": {Image: "busybox"}}}
	before, err := ServiceConfigHash("app", "web", cfg.Services["web"])
	if err != nil {
		t.Fatal(err)
	}
	given := ApplyHostDefaults(cfg, HostDefaults{}, EngineLimits{Memory: 8 << 30, LogDriver: "json-file"})
	after, err := ServiceConfigHash("app", "web", cfg.Services["web"])
	if err != nil || before != after || len(given.Services)+len(given.Jobs)+len(given.Left) != 0 ||
		!reflect.DeepEqual(cfg.Services["web"], &Service{Image: "busybox"}) || cfg.Jobs["seed"].Limits != (Limits{}) {
		t.Errorf("%+v %v %s %s", given, err, before, after)
	}
}

// A job's recipe sets no limits, so it gets the host's, which its digests do not
// cover.
func TestHostDefaultsOfAJob(t *testing.T) {
	cfg := &DillConfig{Jobs: map[string]*Job{"seed": {Image: "busybox"}}}
	ApplyHostDefaults(cfg, HostDefaults{MemoryPercent: 10, PidsLimit: 9, LogMaxSize: 1 << 20}, EngineLimits{Memory: 8 << 30, LogDriver: "k8s-file"})
	got := cfg.Jobs["seed"].Limits
	if got.Memory != 768<<20 || got.PidsLimit != 9 || got.Logging == nil || got.Logging.Driver != "json-file" || *got.Logging.MaxSize != 1<<20 {
		t.Errorf("%+v", got)
	}
}

func TestDefaultMemoryLimit(t *testing.T) {
	for _, c := range []struct {
		percent    int
		host, want int64
	}{
		{0, 8 << 30, 0},
		{50, 0, 0},
		{50, 8 << 30, 4 << 30},
		// A little less memory after a restart gives the same limit.
		{30, 8<<30 - 1<<20, 2432 << 20},
		{30, 8 << 30, 2432 << 20},
		{5, 512 << 20, MemoryStep},
	} {
		if got := (HostDefaults{MemoryPercent: c.percent}).MemoryLimit(c.host); got != c.want {
			t.Errorf("%d%% of %d: %d, want %d", c.percent, c.host, got, c.want)
		}
	}
}

// A journald default driver writes no log files, which is said, and a recipe
// that reserves more than the default limit gets none.
func TestHostDefaultsLeftOut(t *testing.T) {
	cfg := &DillConfig{Services: map[string]*Service{"db": {Image: "busybox", MemReservation: new(int64(2 << 30))}}}
	given := ApplyHostDefaults(cfg, HostDefaults{MemoryPercent: 10, LogMaxSize: 1 << 20}, EngineLimits{Memory: 8 << 30, LogDriver: "journald"})
	if svc := cfg.Services["db"]; svc.MemLimit != nil || svc.Logging != nil || len(given.Left) != 2 || len(given.Services) != 0 {
		t.Errorf("%+v %+v", cfg.Services["db"], given)
	}
}

// The default log size is said to do nothing for what logs to journald, whether
// the recipe says so or the engine does, and only while a size is set.
func TestHostDefaultLogSizeWithJournald(t *testing.T) {
	recipe := func() *DillConfig {
		return &DillConfig{Services: map[string]*Service{
			"files":  {Image: "busybox", Logging: &Logging{Driver: "json-file"}},
			"named":  {Image: "busybox", Logging: &Logging{Driver: "journald"}},
			"silent": {Image: "busybox", Logging: &Logging{Driver: "none"}},
		}, Jobs: map[string]*Job{"seed": {Image: "busybox"}}}
	}
	const note = "The default log size does nothing with the journald driver: "
	for _, c := range []struct {
		engine string
		size   int64
		want   []string
	}{
		{"json-file", 1 << 20, []string{note + "Service named."}},
		{"journald", 1 << 20, []string{note + "Service named, Job seed."}},
		{"journald", 0, nil},
	} {
		if got := ApplyHostDefaults(recipe(), HostDefaults{LogMaxSize: c.size}, EngineLimits{LogDriver: c.engine}).Left; !slices.Equal(got, c.want) {
			t.Errorf("%s, %d: %q", c.engine, c.size, got)
		}
	}
}
