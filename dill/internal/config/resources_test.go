package config

import (
	"strings"
	"testing"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

func TestNormalizeResources(t *testing.T) {
	t.Parallel()
	shares, pids := 512, 100
	got, err := NormalizeResources(&Service{MemLimit: i64(512 << 20), MemReservation: i64(128 << 20), CPUs: f64(0.123456789), CPUShares: &shares, PidsLimit: &pids})
	want := ResourceLimits{Memory: 512 << 20, MemoryReservation: 128 << 20, NanoCPUs: 123450000, CPUShares: 512, PidsLimit: 100}
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	empty, err := NormalizeResources(&Service{})
	if err != nil || !empty.IsZero() {
		t.Fatalf("unset resources: %+v, %v", empty, err)
	}
	unlimited := -1
	got, err = NormalizeResources(&Service{PidsLimit: &unlimited})
	if err != nil || got.PidsLimit != -1 || got.IsZero() {
		t.Fatalf("unlimited PIDs: %+v, %v", got, err)
	}
}

// The quota is rounded down to 0.00001 cores without float error.
func TestNanoCPUsRounding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cpus float64
		want int64
	}{
		{1.5, 1_500_000_000}, {0.01, 10_000_000}, {0.33333, 333_330_000}, {0.5, 500_000_000},
		{1, 1_000_000_000}, {0.123456789, 123_450_000}, {1.000009999, 1_000_000_000},
		{0.1, 100_000_000}, {2.7, 2_700_000_000}, {0.07, 70_000_000}, {1.00001, 1_000_010_000},
		{64, 64_000_000_000},
	} {
		r, err := NormalizeResources(&Service{CPUs: f64(tc.cpus)})
		if err != nil || r.NanoCPUs != tc.want {
			t.Errorf("cpus %v: got %d, %v; want %d", tc.cpus, r.NanoCPUs, err, tc.want)
		}
	}
}

func TestValidateRuntimeResources(t *testing.T) {
	t.Parallel()
	s := func(v int) *int { return &v }
	cases := []struct {
		name  string
		svc   Service
		field string
	}{
		{"memory below 6 MiB", Service{MemLimit: i64(6<<20 - 1)}, "memLimit"},
		{"memory zero", Service{MemLimit: i64(0)}, "memLimit"},
		{"reservation zero", Service{MemReservation: i64(0)}, "memReservation"},
		{"reservation above limit", Service{MemLimit: i64(64 << 20), MemReservation: i64(65 << 20)}, "memReservation"},
		{"shares 1", Service{CPUShares: s(1)}, "cpuShares"},
		{"shares 0", Service{CPUShares: s(0)}, "cpuShares"},
		{"shares too large", Service{CPUShares: s(262145)}, "cpuShares"},
		{"pids 0", Service{PidsLimit: s(0)}, "pidsLimit"},
		{"pids -2", Service{PidsLimit: s(-2)}, "pidsLimit"},
		{"cpus 0", Service{CPUs: f64(0)}, "cpus"},
		{"cpus below 0.01", Service{CPUs: f64(0.009)}, "cpus"},
		{"cpus negative", Service{CPUs: f64(-1)}, "cpus"},
		{"cpus huge", Service{CPUs: f64(1e300)}, "cpus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &DillConfig{Services: map[string]*Service{"web": &tc.svc}}
			err := ValidateRuntime(cfg)
			if err == nil || !strings.Contains(err.Error(), `service "web"`) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("expected service-scoped %s error, got %v", tc.field, err)
			}
		})
	}
	ok := Service{MemLimit: i64(6 << 20), MemReservation: i64(6 << 20), CPUs: f64(0.01), CPUShares: s(2), PidsLimit: s(-1)}
	if err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &ok}}); err != nil {
		t.Fatalf("boundary values rejected: %v", err)
	}
}
