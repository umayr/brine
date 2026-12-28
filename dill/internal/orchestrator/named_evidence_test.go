package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestInspectedContainerNameEvidenceParity(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, actual := range []string{"/actual-name", "", "/requested"} {
			t.Run(adapter+"/"+actual, func(t *testing.T) {
				id := strings.Repeat("a", 64)
				body, err := json.Marshal(map[string]any{"Id": id, "Name": actual, "Config": map[string]any{}, "HostConfig": map[string]any{}, "NetworkSettings": map[string]any{}})
				if err != nil {
					t.Fatal(err)
				}
				engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet {
						t.Fatal("inspect attempted mutation")
					}
					return contextResponse(r, 200, string(body)), nil
				}))
				live, err := engine.InspectConfig(context.Background(), "requested")
				if err != nil || live == nil {
					t.Fatal(err)
				}
				if live.ID != id || live.InspectedName != strings.TrimPrefix(actual, "/") {
					t.Fatalf("actual identity substituted: %+v", live)
				}
				// The plan trusts another spelling of an image's name from Podman only.
				if live.NameResolved != (adapter == "podman") {
					t.Fatalf("image name resolved = %v", live.NameResolved)
				}
				wire, err := json.Marshal(live)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(wire), "InspectedName") {
					t.Fatal("legacy serialized preview changed")
				}
			})
		}
	}
}
