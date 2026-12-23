package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"
)

func TestDockerAnonymous(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	labelled := map[string]string{dockerAnonymousLabel: ""}
	for _, c := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{hex, nil, true},
		{"data", labelled, true},
		{"data", nil, false},
		{hex[1:], nil, false},
		{hex + "0", nil, false},
		{strings.ToUpper(hex), nil, false},
		{"g" + hex[1:], nil, false},
		{"stack_" + hex, nil, false},
	} {
		if got := dockerAnonymous(c.name, c.labels); got != c.want {
			t.Error(c.name, c.labels, got)
		}
	}
}

// The image a container was created from says nothing about the volumes it
// holds: a newer one may have dropped its VOLUME line, leaving an unlabelled
// volume on a path Config.Volumes no longer lists.
func TestDockerUnlabelledVolumeNeedsNoImageDeclaration(t *testing.T) {
	name := strings.Repeat("ab", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reply any
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/app/json"):
			reply = map[string]any{
				"Id": "1", "Config": map[string]any{}, "HostConfig": map[string]any{}, "NetworkSettings": map[string]any{},
				"Mounts": []map[string]any{{"Type": "volume", "Name": name, "Destination": "/data", "RW": true}},
			}
		case strings.HasSuffix(r.URL.Path, "/volumes/"+name):
			reply = map[string]any{"Name": name}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	live, err := (&DockerEngine{cli: cli}).InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if live.VolumesUnread || len(live.AnonymousVolumes) != 1 || live.AnonymousVolumes[0].Source != name {
		t.Fatal(live.VolumesUnread, live.AnonymousVolumes)
	}
}

// Docker makes a bind rslave by itself inside its data root and around it.
func TestDockerAddedPropagation(t *testing.T) {
	bind := func(source, target string) map[string]any {
		return map[string]any{"Type": "bind", "Source": source, "Destination": target, "Propagation": "rslave"}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reply any
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/app/json"):
			reply = map[string]any{"Id": "1", "Config": map[string]any{}, "HostConfig": map[string]any{}, "NetworkSettings": map[string]any{},
				"Mounts": []map[string]any{bind("/var/lib/docker/volumes/v/_data", "/inside"), bind("/var", "/around"), bind("/srv", "/apart")}}
		case strings.HasSuffix(r.URL.Path, "/info"):
			reply = map[string]any{"DockerRootDir": "/var/lib/docker"}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	live, err := (&DockerEngine{cli: cli}).InspectConfig(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(live.AddedPropagation) != 2 || !live.AddedPropagation["/inside"] || !live.AddedPropagation["/around"] {
		t.Fatal(live.AddedPropagation)
	}
}
