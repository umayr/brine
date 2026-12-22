package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/docker/docker/client"
)

// The answers are those a Docker 29.5 engine gave for a registry with a login,
// without one and with the wrong one, and those that say nothing clear.
func TestImageAccessAndLoginAnswers(t *testing.T) {
	for _, tc := range []struct {
		status  int
		message string
		login   bool
		access  ImageAccess
	}{
		{200, "", false, ImageAccessOpen},
		{500, `Head "http://localhost:15001/v2/a/manifests/latest": no basic auth credentials`, true, ImageAccessLoginRequired},
		{500, "unexpected status from HEAD request to http://localhost:15001/v2/a/manifests/latest: 401 Unauthorized", true, ImageAccessLoginRequired},
		{401, "no", true, ImageAccessLoginRequired},
		{403, "denied", false, ImageAccessLoginRequired},
		{404, "manifest unknown: manifest unknown", false, ImageAccessUnknown},
		{404, "pull access denied, repository does not exist or may require 'docker login'", false, ImageAccessUnknown},
		{500, "dial tcp 127.0.0.1:15001: connect: connection refused", false, ImageAccessUnknown},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			if tc.status == 200 {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"message":` + strconv.Quote(tc.message) + `}`))
		}))
		cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.45"))
		if err != nil {
			t.Fatal(err)
		}
		engine := &DockerEngine{cli: cli}
		if got := engine.CheckImageAccess(context.Background(), "localhost:15001/a:latest"); got != tc.access {
			t.Errorf("%d %q: access %v", tc.status, tc.message, got)
		}
		_, err = engine.PullImage(context.Background(), "localhost:15001/a:latest")
		if got := PullNeedsLogin(err); got != tc.login {
			t.Errorf("%d %q: pull needs login %v", tc.status, tc.message, got)
		}
		cli.Close()
		server.Close()
	}
}
