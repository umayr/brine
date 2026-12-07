package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/client"
)

func TestResourceInventoryProjection(t *testing.T) {
	var contradictory atomic.Bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("inventory attempted a mutation")
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		filter := r.URL.Query().Get("filters")
		filtered := filter != ""
		if filtered && filter != `{"dangling":{"true":true}}` {
			t.Errorf("unexpected usage query %q", filter)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/networks"):
			if filtered && contradictory.Load() {
				w.Write([]byte(`[{"Id":"n1"},{"Id":"n2"}]`))
			} else if filtered {
				w.Write([]byte(`[{"Id":"n2"}]`))
			} else {
				w.Write([]byte(`[{"Id":"n2","Name":"z","Driver":"bridge","Scope":"local"},{"Id":"n1","Name":"a","IPAM":{"Config":[{"Subnet":"10.0.0.0/24"}]}}]`))
			}
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			if filtered && contradictory.Load() {
				w.Write([]byte(`{"Volumes":[{"Name":"used"},{"Name":"unused"}]}`))
			} else if filtered {
				w.Write([]byte(`{"Volumes":[{"Name":"unused"}]}`))
			} else {
				w.Write([]byte(`{"Volumes":[{"Name":"used","Mountpoint":"/secret/path","Labels":{"private":"secret"}},{"Name":"unused"}]}`))
			}
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			if r.URL.Query().Get("all") != "1" {
				t.Error("missing all containers")
			}
			w.Write([]byte(`[{"Names":["/stopped"],"State":"exited","NetworkSettings":{"Networks":{"a":{"NetworkID":"n1"}}},"Mounts":[{"Type":"volume","Name":"used","Source":"/secret/path"}]}]`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	got := (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
	if !got.AttachmentsComplete || len(got.Networks) != 2 || len(got.Volumes) != 2 {
		t.Fatalf("unexpected inventory: %+v", got)
	}
	if got.Networks[0].Name != "a" || len(got.Networks[0].Containers) != 1 || got.Networks[0].Containers[0] != "stopped" || *got.Networks[0].UnusedCandidate || !*got.Networks[1].UnusedCandidate {
		t.Fatalf("networks: %+v", got.Networks)
	}
	if got.Volumes[1].Name != "used" || len(got.Volumes[1].Containers) != 1 || *got.Volumes[1].UnusedCandidate || !*got.Volumes[0].UnusedCandidate {
		t.Fatalf("volumes: %+v", got.Volumes)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "/secret/path") {
		t.Fatal("runtime metadata leaked")
	}
	// Lists are separate engine reads; resources can change between them.
	contradictory.Store(true)
	got = (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
	if got.Networks[0].UsageSignal() != "unavailable" || got.Volumes[1].UsageSignal() != "unavailable" ||
		got.Networks[1].UsageSignal() != "unused-candidate" || got.Volumes[0].UsageSignal() != "unused-candidate" {
		t.Fatal("an observed attachment was flagged as an unused candidate, or valid unrelated candidates lost")
	}
}

func TestResourceInventoryUnavailable(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/networks"):
			if r.URL.Query().Get("filters") != "" {
				w.WriteHeader(500)
				return
			}
			w.Write([]byte(`[{"Id":"n","Name":"n"}]`))
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			w.Write([]byte(`{"Volumes":[],"Warnings":["private"]}`))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			w.WriteHeader(500)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	got := (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
	if got.Volumes != nil || got.AttachmentsComplete || len(got.Networks) != 1 || got.Networks[0].UnusedCandidate != nil {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestResourceInventoryEmpty(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("inventory attempted a mutation")
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/volumes") {
			_, _ = w.Write([]byte(`{"Volumes":[]}`))
		} else {
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer s.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	got := (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
	if got.Networks == nil || len(got.Networks) != 0 || got.Volumes == nil || len(got.Volumes) != 0 || !got.AttachmentsComplete {
		t.Fatalf("empty responses confused with unavailable data: %+v", got)
	}
}
