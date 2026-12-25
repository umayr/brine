package orchestrator

import (
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync/atomic"

	"github.com/docker/docker/api/types/versions"
	"github.com/docker/docker/client"
)

// The oldest engines that Dill and Brine work with. Docker 26 is API 1.45.
const (
	oldestDockerAPI = "1.45"
	oldestPodman    = "4.9"
)

// ErrEngineVersionUnread is an engine that answers without its version. It is
// not used, and not said to be old.
var ErrEngineVersionUnread = errors.New("the engine did not say which version it is")

// OldEngineError is an engine older than the oldest supported one.
type OldEngineError struct{ message string }

func (e *OldEngineError) Error() string { return e.message }

// checkEngineVersion refuses an engine that is too old, by the headers it sends
// with every answer. Podman gives its own version beside Docker's.
func checkEngineVersion(h http.Header) error {
	podman, docker := h.Get("Libpod-Api-Version"), h.Get("Api-Version")
	switch {
	case podman != "":
		return checkPodmanVersion(podman)
	case docker == "":
		return ErrEngineVersionUnread
	case versions.LessThan(docker, oldestDockerAPI):
		name := "This Docker"
		if server, ok := strings.CutPrefix(h.Get("Server"), "Docker/"); ok {
			version, _, _ := strings.Cut(server, " ")
			name = "Docker " + version
		}
		return &OldEngineError{fmt.Sprintf("%s (API %s) is too old: Docker 26 (API %s) or newer is needed", name, docker, oldestDockerAPI)}
	}
	return nil
}

func checkPodmanVersion(version string) error {
	if versions.LessThan(version, oldestPodman) {
		return &OldEngineError{fmt.Sprintf("Podman %s is too old: Podman %s or newer is needed", version, oldestPodman)}
	}
	return nil
}

// NewDockerClient opens a client of the Docker API at endpoint, or where
// Docker's environment says when that is empty. Podman has that API too. It
// sends nothing to an engine that is too old or does not say which version it
// is. It asks before the first request, so opening it needs no engine.
func NewDockerClient(endpoint string) (*client.Client, error) {
	// Not DOCKER_API_VERSION, which could name one too old for what is asked.
	opts := []client.Opt{client.WithTLSClientConfigFromEnv(), client.WithHostFromEnv()}
	if endpoint != "" {
		opts = []client.Opt{client.WithHost(endpoint)}
	}
	var requests *http.Client
	cli, err := client.NewClientWithOpts(append(opts, client.WithAPIVersionNegotiation(), func(c *client.Client) error {
		requests = c.HTTPClient()
		return client.WithHTTPClient(requests)(c)
	})...)
	if err != nil {
		return nil, err
	}
	at, err := client.ParseHostURL(cli.DaemonHost())
	if err != nil {
		return nil, err
	}
	requests.Transport = &versionCheck{next: requests.Transport, ping: path.Join("/", at.Path, "_ping")}
	return cli, nil
}

type versionCheck struct {
	next   http.RoundTripper
	ping   string
	passed atomic.Bool
}

func (v *versionCheck) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == v.ping {
		return v.sendPing(r)
	}
	// The client's own ping comes first, but it goes on after one that fails.
	if !v.passed.Load() {
		at := *r.URL
		at.Path, at.RawPath, at.RawQuery = v.ping, "", ""
		response, err := v.sendPing((&http.Request{Method: http.MethodHead, URL: &at, Host: r.Host, Header: http.Header{}}).WithContext(r.Context()))
		if err != nil {
			if r.Body != nil {
				_ = r.Body.Close()
			}
			return nil, err
		}
		_ = response.Body.Close()
	}
	return v.next.RoundTrip(r)
}

// sendPing fails when the engine is refused, so that the client does not settle
// on that engine's API version and asks again the next time.
func (v *versionCheck) sendPing(r *http.Request) (*http.Response, error) {
	response, err := v.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if err := checkEngineVersion(response.Header); err != nil {
		_ = response.Body.Close()
		return nil, err
	}
	v.passed.Store(true)
	return response, nil
}
