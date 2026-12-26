package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// An engine that is too old is sent nothing but the question which version it
// is. One that does not say is not called old, and is not used either.
func TestOldEnginesAreRefused(t *testing.T) {
	for name, c := range map[string]struct {
		headers map[string]string
		old     string // the whole refusal
		unread  bool
	}{
		"Docker 25":         {headers: map[string]string{"Api-Version": "1.44", "Server": "Docker/25.0.5 (linux)"}, old: "Docker 25.0.5 (API 1.44) is too old: Docker 26 (API 1.45) or newer is needed"},
		"an unnamed Docker": {headers: map[string]string{"Api-Version": "1.9"}, old: "This Docker (API 1.9) is too old: Docker 26 (API 1.45) or newer is needed"},
		"Docker 26":         {headers: map[string]string{"Api-Version": "1.45", "Server": "Docker/26.0.0 (linux)"}},
		"Docker 29":         {headers: map[string]string{"Api-Version": "1.52"}},
		"Podman 4.8":        {headers: map[string]string{"Api-Version": "1.41", "Libpod-Api-Version": "4.8.3"}, old: "Podman 4.8.3 is too old: Podman 4.9 or newer is needed"},
		"Podman 4.9":        {headers: map[string]string{"Api-Version": "1.41", "Libpod-Api-Version": "4.9.0"}},
		"Podman 5.10":       {headers: map[string]string{"Api-Version": "1.41", "Libpod-Api-Version": "5.10.0"}},
		"no version":        {unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.Method+" "+r.URL.Path)
				for k, v := range c.headers {
					w.Header().Set(k, v)
				}
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			d, err := NewDockerEngineAt("tcp://" + server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			err = d.cli.ContainerStart(t.Context(), "web", container.StartOptions{})
			refusedAsOld(t, err, c.old)
			if errors.Is(err, ErrEngineVersionUnread) != c.unread {
				t.Errorf("unread: %v", err)
			}
			refused := c.old != "" || c.unread
			if refused != (err != nil) || refused == slices.ContainsFunc(asked, func(s string) bool { return s[:4] == "POST" }) {
				t.Errorf("err %v, asked %v", err, asked)
			}

			if podman := c.headers["Libpod-Api-Version"]; podman != "" {
				_, err := NewPodmanEngine(t.Context(), "tcp://"+server.Listener.Addr().String())
				refusedAsOld(t, err, c.old)
			}
		})
	}
}

func refusedAsOld(t *testing.T, err error, want string) {
	t.Helper()
	got := ""
	if old := new(OldEngineError); errors.As(err, &old) {
		got = old.Error()
	}
	if got != want {
		t.Errorf("refused with %q, want %q (%v)", got, want, err)
	}
}

// An engine that is down is not old, and one that was upgraded is used without
// opening the client again.
func TestAnUpgradedEngineIsUsed(t *testing.T) {
	version, pings := "1.44", 0
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", version)
		if r.Method == http.MethodHead {
			pings++
		}
		_, _ = w.Write([]byte("{}"))
	}))
	cli, err := NewDockerClient("tcp://" + server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	defer server.Close()
	_, err = cli.Info(t.Context())
	refusedAsOld(t, err, "This Docker (API 1.44) is too old: Docker 26 (API 1.45) or newer is needed")
	version = "1.47"
	pings = 0
	for range 3 {
		if _, err := cli.Info(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if cli.ClientVersion() != "1.47" || pings != 1 {
		t.Errorf("client at API %s after %d pings", cli.ClientVersion(), pings)
	}

	server.Close()
	down, err := NewDockerClient("tcp://" + server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = down.Info(context.Background())
	refusedAsOld(t, err, "")
	if !client.IsErrConnectionFailed(err) {
		t.Errorf("down: %v", err)
	}
}
