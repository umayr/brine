package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestProbeErrorNamesFieldWithoutValues(t *testing.T) {
	svc := &config.Service{Devices: []config.Device{{HostPath: "/dev/private-device"}}}
	volumes := []config.VolumeMount{{Type: "volume", Source: "stack_data", Target: "/private/data"}, {Type: "bind", Source: "/private/host", Target: "/private/target"}}
	for message, want := range map[string]string{
		"invalid mount config for type \"bind\": bind source path does not exist: /private/host": "mounts[1].source (not found by the engine)",
		"error gathering device information: /dev/private-device: no such file or directory":     "devices[0].hostPath (not found by the engine)",
		"duplicate mount point: /private/target":                                                 "mounts[1]",
		"No such image: private.example/image:1":                                                 "image (not found by the engine)",
		"invalid sysctl private.value":                                                           "sysctls",
		"private refusal":                                                                        "its container options",
	} {
		cause := errors.New(message)
		err := &ProbeError{Service: "app", Field: rejectedField(svc, volumes, cause), cause: cause}
		if got := err.Error(); got != `service "app": the engine rejected `+want+"; nothing was stopped or removed" || strings.Contains(got, "private") {
			t.Errorf("%q: %s", message, got)
		}
		if !errors.Is(err, cause) {
			t.Error("cause lost")
		}
	}
}

func TestOnlyUnmanagedProbesAreRemoved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed string
		want    bool
	}{{"/dill-probe-0011", "", true}, {"dill-probe-0011", "", true}, {"/app_web", "", false}, {"/dill-probe-0011", "true", false}} {
		if got := isProbe([]string{tc.name}, map[string]string{"dill.managed": tc.managed}); got != tc.want {
			t.Errorf("isProbe(%q, managed=%q) = %v", tc.name, tc.managed, got)
		}
	}
}

// A decorator that checks StartService must not let a probe past the same check.
func TestDisposableGuardrailsCoverProbes(t *testing.T) {
	e := &disposableEngine{cfg: &config.DillConfig{}, stack: "mine"}
	if err := e.ProbeService(context.Background(), "app", &config.Service{}, "other"); !errors.Is(err, ErrDisposableOwnership) {
		t.Fatalf("err = %v", err)
	}
}
