package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/docker/docker/client"
)

// An image the engine keeps because something still uses it is ErrImageKept,
// on both engines. One that is gone already is removed, and any other refusal
// stays an error that is not ErrImageKept.
func TestRemoveImageKeptByTheEngine(t *testing.T) {
	t.Run("docker", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
			kept   bool
			ok     bool
		}{
			{"in use", http.StatusConflict, `{"message":"conflict: unable to delete a820ce839666 (cannot be forced) - image is being used by running container 61e811fe32d5"}`, true, false},
			{"gone", http.StatusNotFound, `{"message":"No such image: a820ce839666"}`, false, true},
			{"server failure", http.StatusInternalServerError, `{"message":"boom"}`, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				}))
				defer server.Close()
				cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.43"))
				if err != nil {
					t.Fatal(err)
				}
				defer cli.Close()
				err = (&DockerEngine{cli: cli}).RemoveImage(context.Background(), "a820ce839666", false)
				if tc.ok != (err == nil) || tc.kept != errors.Is(err, ErrImageKept) {
					t.Fatalf("err = %v", err)
				}
			})
		}
	})
	t.Run("podman", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
			kept bool
			ok   bool
		}{
			{"in use", `{"Errors":["image used by 61e811fe32d5: image is in use by a container: consider listing external containers and force-removing image"],"ExitCode":2}`, true, false},
			{"gone", `{"Errors":["a820ce839666: image not known"],"ExitCode":1}`, false, true},
			{"other", `{"Errors":["boom"],"ExitCode":125}`, false, false},
			{"removed", `{"Deleted":["a820ce839666"],"ExitCode":0}`, false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p, conn := newContextTestEngine(t, context.Background())
				conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						return contextResponse(r, http.StatusOK, `{"Id":"a820ce839666aaaa"}`), nil
					}
					return contextResponse(r, http.StatusOK, tc.body), nil
				})
				err := p.RemoveImage(context.Background(), "a820ce839666", false)
				if tc.ok != (err == nil) || tc.kept != errors.Is(err, ErrImageKept) {
					t.Fatalf("err = %v", err)
				}
			})
		}
	})
}
