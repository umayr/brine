package orchestrator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/umayr/brine/dill/internal/config"
)

// The gate runs before any engine access, so zero-value engines suffice.
func TestDangerousCapabilityRequiresPrivilegeAuthorization(t *testing.T) {
	for _, c := range []string{"SYS_ADMIN", "SYS_MODULE", "SYS_RAWIO", "SYS_PTRACE", "BPF", "PERFMON", "MAC_ADMIN", "DAC_READ_SEARCH"} {
		svc := &config.Service{Image: "busybox", CapAdd: []string{"CHOWN", c}}
		for name, start := range map[string]func() error{
			"docker": func() error {
				_, err := (&DockerEngine{}).startService(context.Background(), "app", svc, "stack", StartOptions{}, "")
				return err
			},
			"podman": func() error {
				_, err := (&PodmanEngine{}).startService(context.Background(), "app", svc, "stack", StartOptions{}, "")
				return err
			},
		} {
			err := start()
			if !errors.Is(err, ErrPrivilegeDenied) || !strings.Contains(err.Error(), c) || !strings.Contains(err.Error(), "--allow-privileged") {
				t.Errorf("%s %s: %v", name, c, err)
			}
		}
	}
}

func TestDirectStartRefusesDangerousCapability(t *testing.T) {
	_, err := DirectStartIDs(context.Background(), nil, "stack", map[string]*config.Service{"app": {CapAdd: []string{"BPF"}}}, nil, true)
	if !errors.Is(err, ErrPrivilegeDenied) {
		t.Fatalf("got %v", err)
	}
}

func TestToDeviceMappings(t *testing.T) {
	got := toDeviceMappings([]config.Device{
		{HostPath: "/dev/dri/card0"},
		{HostPath: "/dev/fuse", ContainerPath: "/dev/f", Permissions: "rw"},
	})
	want := []container.DeviceMapping{
		{PathOnHost: "/dev/dri/card0", PathInContainer: "/dev/dri/card0", CgroupPermissions: "rwm"},
		{PathOnHost: "/dev/fuse", PathInContainer: "/dev/f", CgroupPermissions: "rw"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestHostPidModeRequiresPrivilegeAuthorization(t *testing.T) {
	svc := &config.Service{Image: "busybox", PidMode: "host"}
	for name, start := range map[string]func() error{
		"docker": func() error {
			_, err := (&DockerEngine{}).startService(context.Background(), "app", svc, "stack", StartOptions{}, "")
			return err
		},
		"podman": func() error {
			_, err := (&PodmanEngine{}).startService(context.Background(), "app", svc, "stack", StartOptions{}, "")
			return err
		},
	} {
		err := start()
		if !errors.Is(err, ErrPrivilegeDenied) || !strings.Contains(err.Error(), "pidMode") || !strings.Contains(err.Error(), "--allow-privileged") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDirectStartRefusesHostPidMode(t *testing.T) {
	_, err := DirectStartIDs(context.Background(), nil, "stack", map[string]*config.Service{"app": {PidMode: "host"}}, nil, true)
	if !errors.Is(err, ErrPrivilegeDenied) {
		t.Fatalf("got %v", err)
	}
}
