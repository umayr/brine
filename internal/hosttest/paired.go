package hosttest

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	networks "github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
)

// UnixProxy listens at socket for the engine API at address, tcp:// or unix://.
func UnixProxy(t testing.TB, socket, address string) string {
	t.Helper()
	kind, to, ok := strings.Cut(address, "://")
	if !ok {
		kind, to = "tcp", address
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial(kind, to)
			if err != nil {
				in.Close()
				continue
			}
			go func() { _, _ = io.Copy(out, in); out.Close() }()
			go func() { _, _ = io.Copy(in, out); in.Close() }()
		}
	}()
	return socket
}

// RemoveStacks removes what the stacks of a test made on an engine, and nothing else.
func RemoveStacks(t testing.TB, address string, stacks ...string) {
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Logf("cleanup: %v", err)
		return
	}
	defer docker.Close()
	ctx := context.Background()
	for _, stack := range stacks {
		match := filters.NewArgs(filters.Arg("label", "dill.stack="+stack))
		containers, _ := docker.ContainerList(ctx, container.ListOptions{All: true, Filters: match})
		for _, c := range containers {
			_ = docker.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
		}
		nets, _ := docker.NetworkList(ctx, networks.ListOptions{Filters: match})
		for _, n := range nets {
			_ = docker.NetworkRemove(ctx, n.ID)
		}
		volumes, _ := docker.VolumeList(ctx, volume.ListOptions{Filters: match})
		for _, v := range volumes.Volumes {
			_ = docker.VolumeRemove(ctx, v.Name, true)
		}
	}
}
