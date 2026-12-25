package core_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A volume only a job mounts carries the stack's labels, so that deleting the
// stack's data knows it. Like a real engine, the fake one makes a named volume
// without labels for a container that mounts one that is not there.
func TestJobOnlyVolumeIsLabelled(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		t.Run(adapter, func(t *testing.T) {
			var mu sync.Mutex
			volumes := map[string]map[string]string{}
			var job map[string]any
			id := strings.Repeat("a", 64)
			mounted := regexp.MustCompile(`"(?:Source|Name)":"(stack_[a-z]+)"`)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Api-Version", "1.45")
				w.Header().Set("Libpod-API-Version", "5.0.0")
				reply := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
				missing := func() { reply(404, map[string]any{"message": "missing", "cause": "no such object", "response": 404}) }
				body, _ := io.ReadAll(r.Body)
				path := r.URL.Path
				volume := regexp.MustCompile(`/volumes/([^/]+?)(?:/json|/exists)?$`).FindStringSubmatch(path)
				switch {
				case strings.HasSuffix(path, "/_ping"):
				case strings.HasSuffix(path, "/info"):
					reply(200, map[string]any{})
				case strings.HasSuffix(path, "/volumes/create"):
					var v struct {
						Name          string
						Labels, Label map[string]string
					}
					_ = json.Unmarshal(body, &v)
					if v.Labels == nil {
						v.Labels = v.Label
					}
					volumes[v.Name] = v.Labels
					reply(201, map[string]any{"Name": v.Name, "Labels": v.Labels})
				case volume != nil:
					labels, ok := volumes[volume[1]]
					if !ok {
						missing()
						return
					}
					if strings.HasSuffix(path, "/exists") {
						w.WriteHeader(204)
						return
					}
					reply(200, map[string]any{"Name": volume[1], "Driver": "local", "Labels": labels})
				case strings.Contains(path, "/images/"):
					reply(200, map[string]any{"Id": "sha256:" + id, "Os": "linux", "Architecture": "amd64", "Config": map[string]any{}})
				case strings.HasSuffix(path, "/networks/json"), strings.HasSuffix(path, "/networks") && r.Method == http.MethodGet:
					reply(200, []any{map[string]any{"Name": "stack", "name": "stack", "Id": id, "Labels": map[string]string{"dill.managed": "true", "dill.stack": "stack"}}})
				case strings.HasSuffix(path, "/exists"):
					w.WriteHeader(204)
				case strings.Contains(path, "/networks"):
					reply(200, map[string]any{"Name": "stack", "name": "stack", "Id": id, "Labels": map[string]string{"dill.managed": "true", "dill.stack": "stack"}})
				case strings.HasSuffix(path, "/containers/create"):
					for _, m := range mounted.FindAllStringSubmatch(string(body), -1) {
						if _, ok := volumes[m[1]]; !ok {
							volumes[m[1]] = nil
						}
					}
					var sent map[string]any
					_ = json.Unmarshal(body, &sent)
					labels, _ := sent["Labels"].(map[string]any)
					if labels == nil {
						labels, _ = sent["labels"].(map[string]any)
					}
					if _, ok := labels[orchestrator.JobNameLabel]; ok {
						job = labels
					}
					reply(201, map[string]any{"Id": id})
				case strings.HasSuffix(path, "/start"):
					w.WriteHeader(204)
				case strings.HasSuffix(path, "/wait"):
					if adapter == "docker" {
						reply(200, map[string]any{"StatusCode": 0})
					} else {
						reply(200, 0)
					}
				case strings.HasSuffix(path, "/containers/json"):
					reply(200, []any{})
				case r.Method == http.MethodDelete:
					reply(200, []map[string]any{{"Id": id}})
				case strings.Contains(path, "/containers/"):
					if job == nil || strings.Contains(path, "probe") {
						missing()
						return
					}
					reply(200, map[string]any{"Id": id, "Image": "sha256:" + id, "Config": map[string]any{"Labels": job},
						"State": map[string]any{"Status": "exited", "ExitCode": 0}})
				default:
					t.Errorf("unexpected request %s %s", r.Method, path)
					w.WriteHeader(500)
				}
			}))
			t.Cleanup(server.Close)
			var engine orchestrator.Engine
			var err error
			if address := "tcp://" + server.Listener.Addr().String(); adapter == "docker" {
				engine, err = orchestrator.NewDockerEngineAt(address)
			} else {
				engine, err = orchestrator.NewPodmanEngine(context.Background(), address)
			}
			if err != nil {
				t.Fatal(err)
			}
			declared := map[string]config.VolumeDeclaration{"backups": {Ownership: config.VolumeManaged}}
			cfg := &core.Config{Name: "stack", Engine: adapter, Volumes: declared,
				Jobs: map[string]*config.Job{"backup": {Image: "app:1", Command: []string{"true"}, Trigger: "manual", DeclaredVolumes: declared,
					Mounts: []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"backups","target":"/backups"}`)}}},
				Services: map[string]*config.Service{"web": {Image: "web"}},
			}
			if err := config.BindVolumes(&config.DillConfig{Volumes: declared, Jobs: cfg.Jobs, Services: cfg.Services}); err != nil {
				t.Fatal(err)
			}
			if err := core.RunJob(context.Background(), engine, "stack", cfg, "backup", false); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if labels := volumes["stack_backups"]; labels["dill.managed"] != "true" || labels["dill.stack"] != "stack" {
				t.Fatalf("volumes: %v", volumes)
			}
		})
	}
}
