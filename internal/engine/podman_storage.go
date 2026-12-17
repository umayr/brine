package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"

	cerrdefs "github.com/containerd/errdefs"
)

// ReadPodmanStorage returns Podman's graph root, exactly as reported, and the
// user ID a rootless Podman runs as, 0 for a rootful one. Only Podman's own
// API reports the user, not the Docker-compatible one. An empty graph root
// means it was not reported.
func (e *DockerEngine) ReadPodmanStorage(ctx context.Context) (string, uint32, error) {
	dial := e.cli.Dialer()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }, DisableKeepAlives: true}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://podman/v4.0.0/libpod/info", nil)
	if err != nil {
		return "", 0, err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return "", 0, cerrdefs.ErrUnavailable.WithMessage("podman did not answer")
	}
	defer response.Body.Close()
	var info struct {
		Host struct {
			Security struct {
				Rootless *bool `json:"rootless"`
			} `json:"security"`
			IDMappings struct {
				UIDMap []struct {
					ContainerID uint32 `json:"container_id"`
					HostID      uint32 `json:"host_id"`
				} `json:"uidmap"`
			} `json:"idMappings"`
		} `json:"host"`
		Store struct {
			GraphRoot string `json:"graphRoot"`
		} `json:"store"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&info) != nil || info.Host.Security.Rootless == nil {
		return "", 0, errors.New("podman information unavailable")
	}
	if !*info.Host.Security.Rootless {
		return info.Store.GraphRoot, 0, nil
	}
	for _, mapping := range info.Host.IDMappings.UIDMap {
		if mapping.ContainerID == 0 {
			return info.Store.GraphRoot, mapping.HostID, nil
		}
	}
	return "", 0, errors.New("podman's user is unknown")
}
