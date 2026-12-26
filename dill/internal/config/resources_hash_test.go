package config

import "testing"

func TestServiceConfigHashResources(t *testing.T) {
	t.Parallel()
	hash := func(svc *Service) string {
		t.Helper()
		h, err := ServiceConfigHash("stack", "app", svc)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	base := hash(&Service{Image: "app:latest"})
	shares, pids := 512, 100
	for _, svc := range []*Service{
		{Image: "app:latest", Cpuset: "0-1"},
		{Image: "app:latest", MemLimit: new(int64(512 << 20))},
		{Image: "app:latest", MemReservation: new(int64(128 << 20))},
		{Image: "app:latest", CPUs: new(0.5)},
		{Image: "app:latest", CPUShares: &shares},
		{Image: "app:latest", PidsLimit: &pids},
	} {
		if hash(svc) == base {
			t.Fatalf("resource change did not change hash: %+v", svc)
		}
	}
	a := &Service{Image: "app:latest", MemLimit: new(int64(512 << 20)), CPUs: new(0.123456789)}
	b := &Service{Image: "app:latest", MemLimit: new(int64(536870912)), CPUs: new(0.12345)}
	if hash(a) != hash(b) {
		t.Fatal("equivalent memory sizes and CPU quotas should hash identically")
	}
}

func TestServiceConfigHashSecurityFields(t *testing.T) {
	t.Parallel()
	hash := func(svc *Service) string {
		t.Helper()
		h, err := ServiceConfigHash("stack", "app", svc)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	a := &Service{Image: "app", CapAdd: []string{"NET_ADMIN", "CHOWN"}, Devices: []Device{{HostPath: "/dev/a"}, {HostPath: "/dev/b", ContainerPath: "/dev/c", Permissions: "r"}}}
	b := &Service{Image: "app", CapAdd: []string{"CHOWN", "NET_ADMIN"}, Devices: []Device{{HostPath: "/dev/b", ContainerPath: "/dev/c", Permissions: "r"}, {HostPath: "/dev/a", ContainerPath: "/dev/a", Permissions: "rwm"}}}
	if hash(a) != hash(b) {
		t.Fatal("capAdd order and device defaults must not change the hash")
	}
	c := &Service{Image: "app", CapAdd: []string{"CHOWN"}, Devices: a.Devices}
	if hash(a) == hash(c) {
		t.Fatal("capAdd change must change the hash")
	}
}
