package orchestrator

import (
	"reflect"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/docker/go-connections/nat"

	"github.com/umayr/brine/dill/internal/config"
)

func TestDockerPortsAreTheConfiguredOnes(t *testing.T) {
	bindings := nat.PortMap{
		"80/tcp": {{HostPort: ""}, {HostIP: "::1", HostPort: "8080"}},
		"53/udp": {{HostIP: "127.0.0.1", HostPort: "0"}},
	}
	exposed := nat.PortSet{"80/tcp": {}, "53/udp": {}, "9/tcp": {}}
	want := []config.PortBinding{
		{Target: "9", Protocol: "tcp"},
		{Target: "53", Protocol: "udp", HostIP: "127.0.0.1", Published: "0"},
		{Target: "80", Protocol: "tcp", Published: "0"},
		{Target: "80", Protocol: "tcp", HostIP: "::1", Published: "8080"},
	}
	for range 20 {
		if got := dockerPorts("app", bindings, exposed); !reflect.DeepEqual(got, want) {
			t.Fatalf("%+v", got)
		}
	}
	for _, mode := range []string{"host", "none", "container:abc"} {
		if got := dockerPorts(container.NetworkMode(mode), bindings, exposed); got != nil {
			t.Fatal(mode, got)
		}
	}
}
