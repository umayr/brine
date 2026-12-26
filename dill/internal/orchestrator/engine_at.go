package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"syscall"

	"github.com/docker/docker/client"
)

var (
	// ErrNoEngine is an address without a socket, where no engine is. Every other
	// failure leaves open whether one is there.
	ErrNoEngine = errors.New("no engine is there")
	// ErrEngineStopped is an address that refuses the connection.
	ErrEngineStopped = errors.New("the connection is refused, so the engine there is stopped")
)

// EngineAt asks which engine answers at endpoint, or where Docker's environment
// says when that is empty: "docker" or "podman". Podman has Docker's API too, and
// often its address. address is the one that was asked.
func EngineAt(ctx context.Context, endpoint string) (kind, address string, err error) {
	cli, err := NewDockerClient(endpoint)
	if err != nil {
		return "", endpoint, err
	}
	defer cli.Close()
	address = cli.DaemonHost()
	at, err := client.ParseHostURL(address)
	if err != nil {
		return "", address, err
	}
	check := cli.HTTPClient().Transport.(*versionCheck)
	scheme, name := "http", at.Host
	if next, ok := check.next.(*http.Transport); ok && next.TLSClientConfig != nil {
		scheme = "https"
	}
	if at.Scheme != "tcp" {
		name = "localhost" // the socket is dialled, whatever the request names
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+name+path.Join("/", at.Path, "_ping"), nil)
	if err != nil {
		return "", address, err
	}
	response, err := cli.HTTPClient().Do(request)
	switch {
	case errors.Is(err, syscall.ENOENT):
		return "", address, fmt.Errorf("%s: %w", address, ErrNoEngine)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "", address, fmt.Errorf("%s: %w", address, ErrEngineStopped)
	case err != nil:
		return "", address, fmt.Errorf("%s: %w", address, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", address, fmt.Errorf("%s answered %s", address, response.Status)
	}
	if response.Header.Get("Libpod-Api-Version") != "" {
		return "podman", address, nil
	}
	return "docker", address, nil
}

// HoldsStack reports whether the engine has anything of the stack: a container,
// also one of a job, a volume or a network.
func HoldsStack(ctx context.Context, engine Engine, stack string) (bool, error) {
	for _, list := range []func(context.Context, string) ([]string, error){engine.ListStack, engine.ListJobs, engine.ListStackVolumes, engine.ListStackNetworks} {
		if names, err := list(ctx, stack); err != nil || len(names) > 0 {
			return err == nil, err
		}
	}
	return false, nil
}
