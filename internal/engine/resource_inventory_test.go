package engine

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
	if got.Networks[0].UsageSignal() != "not-flagged" || got.Volumes[1].UsageSignal() != "not-flagged" ||
		got.Networks[1].UsageSignal() != "unused-candidate" || got.Volumes[0].UsageSignal() != "unused-candidate" {
		t.Fatal("an observed attachment was flagged as an unused candidate, or valid unrelated candidates lost")
	}
}

// Nothing mounts the volumes Dill keeps as notes, and none is called unused.
func TestResourceInventoryKeepsDillsMarks(t *testing.T) {
	const volumes = `{"Volumes":[
		{"Name":"dill-move-1","Labels":{"dill.move-mark":"app","dill.move":"m1"}},
		{"Name":"dill-snapshot-1","Labels":{"dill.snapshot-run":"r1","dill.job-stack":"app"}},
		{"Name":"dill-state-1","Labels":{"dill.state-marker":"1"}},
		{"Name":"dill-state-unlabelled"},
		{"Name":"plain","Labels":{"dill.managed":"true","dill.stack":"app"}}]}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/volumes"):
			w.Write([]byte(volumes))
		default:
			w.Write([]byte(`[]`))
		}
	}))
	defer s.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	got := (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
	said := map[string]string{}
	for _, v := range got.Volumes {
		said[v.Name] = v.UsageSignal()
	}
	want := map[string]string{"dill-move-1": "not-flagged", "dill-snapshot-1": "not-flagged", "dill-state-1": "not-flagged",
		"dill-state-unlabelled": "not-flagged", "plain": "unused-candidate"}
	if !maps.Equal(said, want) {
		t.Fatalf("volumes: %v", said)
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

// Stopped containers, and ones Brine did not make, use what they name even when
// the engine calls it dangling. What no known container uses is not called
// unused unless every list was read.
func TestResourceInventoryUse(t *testing.T) {
	for _, test := range []struct {
		fails                 string
		used, free, notInList string
	}{
		{fails: "", used: "not-flagged", free: "unused-candidate", notInList: "not-flagged"},
		{fails: "containers", used: "unavailable", free: "unavailable", notInList: "not-flagged"},
		{fails: "dangling", used: "not-flagged", free: "unavailable", notInList: "unavailable"},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			dangling := r.URL.Query().Get("filters") != ""
			containers := strings.HasSuffix(r.URL.Path, "/containers/json")
			if test.fails == "containers" && containers || test.fails == "dangling" && dangling {
				w.WriteHeader(500)
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/networks"):
				if dangling {
					w.Write([]byte(`[{"Id":"n1"},{"Id":"n2"},{"Id":"n3"}]`))
				} else {
					w.Write([]byte(`[{"Id":"n1","Name":"a-stopped"},{"Id":"n2","Name":"b-created"},{"Id":"n3","Name":"c-free"},{"Id":"n4","Name":"d-busy"}]`))
				}
			case strings.HasSuffix(r.URL.Path, "/volumes"):
				if dangling {
					w.Write([]byte(`{"Volumes":[{"Name":"a-stopped"},{"Name":"c-free"}]}`))
				} else {
					w.Write([]byte(`{"Volumes":[{"Name":"a-stopped"},{"Name":"c-free"},{"Name":"d-busy"}]}`))
				}
			case containers:
				// Neither has a label; the one that never ran has no network ID.
				w.Write([]byte(`[{"Names":["/byhand"],"State":"exited","NetworkSettings":{"Networks":{"a-stopped":{"NetworkID":"n1"}}},"Mounts":[{"Type":"volume","Name":"a-stopped"}]},
					{"Names":["/never"],"State":"created","NetworkSettings":{"Networks":{"b-created":{"NetworkID":""}}},"Mounts":[]}]`))
			}
		}))
		cli, err := client.NewClientWithOpts(client.WithHost(s.URL), client.WithVersion("1.45"))
		if err != nil {
			t.Fatal(err)
		}
		got := (&DockerEngine{cli: cli}).ReadResourceInventory(context.Background())
		cli.Close()
		s.Close()
		if len(got.Networks) != 4 || len(got.Volumes) != 3 {
			t.Fatalf("%q: %+v", test.fails, got)
		}
		signals := []string{
			got.Networks[0].UsageSignal(), got.Networks[1].UsageSignal(), got.Networks[2].UsageSignal(), got.Networks[3].UsageSignal(),
			got.Volumes[0].UsageSignal(), got.Volumes[1].UsageSignal(), got.Volumes[2].UsageSignal(),
		}
		want := []string{test.used, test.used, test.free, test.notInList, test.used, test.free, test.notInList}
		if !slices.Equal(signals, want) {
			t.Errorf("%q: %v, want %v", test.fails, signals, want)
		}
	}
}
