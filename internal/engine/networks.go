package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"
)

// MadeByBrineLabel is on every network CreateNetwork makes.
const MadeByBrineLabel = "brine.network"

// NetworkSpec is a bridge network to make. Subnet and Gateway are IPv4, and
// empty leaves them to the engine.
type NetworkSpec struct {
	Name, Subnet, Gateway string
	Internal, IPv6        bool
}

// Route is one of a host's IPv4 routes.
type Route struct {
	Prefix    netip.Prefix
	Interface string
}

// NetworkManager is an optional capability: making and removing networks.
type NetworkManager interface {
	CreateNetwork(context.Context, NetworkSpec) error
	RemoveNetwork(ctx context.Context, id string) error
	// HostRoutes are the IPv4 routes of the engine's host, the default one left
	// out. self is the ID of the caller's own container, whose routes are not
	// the host's, or empty when the caller runs on the host itself.
	HostRoutes(ctx context.Context, self string) ([]Route, error)
}

// fixedNetwork says why a network is never removed, or "".
func fixedNetwork(name, stack string) string {
	switch name {
	case "bridge", "host", "none", "podman", "default", "ingress", "docker_gwbridge":
		return "the engine's own"
	}
	if stack != "" {
		return "owned by stack " + stack
	}
	return ""
}

// ReservedNetworkName reports a name the engines keep for themselves.
func ReservedNetworkName(name string) bool { return fixedNetwork(name, "") != "" }

func (e *DockerEngine) CreateNetwork(ctx context.Context, spec NetworkSpec) error {
	defer Changing()()
	options := network.CreateOptions{Driver: "bridge", Internal: spec.Internal, EnableIPv6: &spec.IPv6,
		Labels: map[string]string{MadeByBrineLabel: "true"}}
	if spec.Subnet != "" {
		options.IPAM = &network.IPAM{Config: []network.IPAMConfig{{Subnet: spec.Subnet, Gateway: spec.Gateway}}}
	}
	_, err := e.cli.NetworkCreate(ctx, spec.Name, options)
	return err
}

func (e *DockerEngine) RemoveNetwork(ctx context.Context, id string) error {
	defer Changing()()
	return e.cli.NetworkRemove(ctx, id)
}

const routeTable = "/proc/net/route"

func (e *DockerEngine) HostRoutes(ctx context.Context, self string) ([]Route, error) {
	if self == "" {
		data, err := os.ReadFile(routeTable)
		if err != nil {
			return nil, err
		}
		return parseRoutes(string(data))
	}
	// A container on the host's network sees the host's routes. It is made of
	// the caller's own image, which is there.
	own, err := e.cli.ContainerInspect(ctx, self)
	if err != nil {
		return nil, err
	}
	return e.routesFrom(ctx, own.Image)
}

// routesFrom reads the host's routes in a short-lived container of image.
func (e *DockerEngine) routesFrom(ctx context.Context, image string) ([]Route, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	made, err := e.cli.ContainerCreate(ctx,
		&container.Config{Image: image, Entrypoint: []string{"cat"}, Cmd: []string{routeTable}, Healthcheck: &container.HealthConfig{Test: []string{"NONE"}}},
		&container.HostConfig{NetworkMode: "host"}, nil, nil, "")
	if err != nil {
		return nil, err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = e.cli.ContainerRemove(ctx, made.ID, container.RemoveOptions{Force: true})
	}()
	done, failed := e.cli.ContainerWait(ctx, made.ID, container.WaitConditionNextExit)
	if err := e.cli.ContainerStart(ctx, made.ID, container.StartOptions{}); err != nil {
		return nil, err
	}
	select {
	case err := <-failed:
		return nil, err
	case result := <-done:
		if result.StatusCode != 0 {
			return nil, fmt.Errorf("reading the routes exited with %d", result.StatusCode)
		}
	}
	logs, err := e.cli.ContainerLogs(ctx, made.ID, container.LogsOptions{ShowStdout: true})
	if err != nil {
		return nil, err
	}
	defer logs.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, logs); err != nil {
		return nil, err
	}
	return parseRoutes(out.String())
}

var errRoutes = errors.New("unreadable route table")

// parseRoutes reads /proc/net/route.
func parseRoutes(table string) ([]Route, error) {
	lines := strings.Split(strings.TrimSpace(table), "\n")
	if !strings.HasPrefix(lines[0], "Iface") {
		return nil, errRoutes
	}
	out := []Route{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 {
			return nil, errRoutes
		}
		// The kernel prints each address as the number its bytes make here.
		var address, mask [4]byte
		for _, f := range []struct {
			text string
			to   *[4]byte
		}{{fields[1], &address}, {fields[7], &mask}} {
			n, err := strconv.ParseUint(f.text, 16, 32)
			if err != nil {
				return nil, errRoutes
			}
			binary.NativeEndian.PutUint32(f.to[:], uint32(n))
		}
		length := bits.OnesCount32(binary.BigEndian.Uint32(mask[:]))
		if length > 0 {
			out = append(out, Route{netip.PrefixFrom(netip.AddrFrom4(address), length).Masked(), fields[0]})
		}
	}
	return slices.Clip(out), nil
}
