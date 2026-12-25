package orchestrator

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"
)

func TestDockerHelperRemovalUnderWayIsWaitedFor(t *testing.T) {
	for name, waited := range map[string]struct {
		status int
		body   string
		fails  bool
	}{
		"removed":      {http.StatusOK, `{"StatusCode":137}`, false},
		"gone by then": {http.StatusNotFound, `{"message":"No such container"}`, false},
		"unknown":      {http.StatusInternalServerError, `{"message":"no answer"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			asked := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, `{"message":"removal of container helper is already in progress"}`)
					return
				}
				asked = r.URL.String()
				w.WriteHeader(waited.status)
				_, _ = io.WriteString(w, waited.body)
			}))
			defer server.Close()
			cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.44"))
			if err != nil {
				t.Fatal(err)
			}
			err = (&DockerEngine{cli: cli}).RemoveHelper(t.Context(), "helper")
			if (err != nil) != waited.fails || !strings.Contains(asked, "/containers/helper/wait?condition=removed") {
				t.Fatalf("%v, asked %q", err, asked)
			}
		})
	}
}
