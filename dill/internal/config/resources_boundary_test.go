package config

import "testing"

// These are normalization checks, not evidence of engine or cgroup enforcement.
func TestResourceBoundaryEquivalence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a, b Service
		want ResourceLimits
	}{
		{"cpu precision", Service{CPUs: new(1.000009999)}, Service{CPUs: new(float64(1))}, ResourceLimits{NanoCPUs: 1000000000}},
		{"memory", Service{MemLimit: new(int64(1 << 30)), MemReservation: new(int64(1 << 29))}, Service{MemLimit: new(int64(1024 << 20)), MemReservation: new(int64(536870912))}, ResourceLimits{Memory: 1 << 30, MemoryReservation: 1 << 29}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := NormalizeResources(&tc.a)
			if err != nil {
				t.Fatal(err)
			}
			b, err := NormalizeResources(&tc.b)
			if err != nil {
				t.Fatal(err)
			}
			if a != tc.want || b != tc.want {
				t.Fatalf("normalized resources: %+v and %+v; want %+v", a, b, tc.want)
			}
		})
	}
}
