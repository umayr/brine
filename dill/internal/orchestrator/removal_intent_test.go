package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestAdapterRemovalIntentPinsOwnershipAndIDs(t *testing.T) {
	// An up tries to remove an orphan that did not stop; a down leaves it.
	t.Run("up", func(t *testing.T) { testRemovalPins(t, (*RemovalIntent).Remove, 2) })
	t.Run("down", func(t *testing.T) {
		testRemovalPins(t, func(i *RemovalIntent, ctx context.Context, e RemovalEngine, r OwnedResource) error {
			return i.Leaving(e, r, true, true).Take(ctx)
		}, 1)
	})
}

// testRemovalPins tests a way to remove a container, with how many changes it
// tries when the stop fails.
func testRemovalPins(t *testing.T, remove func(*RemovalIntent, context.Context, RemovalEngine, OwnedResource) error, after int) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, scenario := range []string{"owned", "same-stack-name-reuse", "foreign-name-reuse", "stop-failure", "reuse-after-stop", "cancelled"} {
			t.Run(adapter+"/"+scenario, func(t *testing.T) {
				id, labels := "captured-id", `{"dill.managed":"true","dill.stack":"stack","dill.service":"app"}`
				var mutations []string
				engine := guardrailAdapter(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						return contextResponse(r, 200, `{"Id":"`+id+`","Config":{"Labels":`+labels+`},"HostConfig":{},"NetworkSettings":{}}`), nil
					}
					mutations = append(mutations, r.Method+" "+r.URL.Path)
					if strings.HasSuffix(r.URL.Path, "/stop") {
						if scenario == "reuse-after-stop" {
							id = "replacement-id"
						}
						if scenario == "stop-failure" {
							return contextResponse(r, 500, `{"message":"stop failed","response":500}`), nil
						}
					}
					if adapter == "podman" && r.Method == http.MethodDelete {
						return contextResponse(r, 200, `[]`), nil
					}
					return contextResponse(r, 204, ""), nil
				}))
				intent, err := CaptureRemovalIntent(context.Background(), engine, "stack", []RemovalTarget{{Name: "stack_app", Service: "app"}})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				switch scenario {
				case "same-stack-name-reuse":
					id = "replacement-id"
				case "foreign-name-reuse":
					id = "foreign-id"
					labels = `{}`
				case "cancelled":
					cancel()
				}
				err = remove(intent, ctx, engine, intent.Resources[0])
				switch scenario {
				case "same-stack-name-reuse", "foreign-name-reuse":
					if !errors.Is(err, ErrOwnershipConflict) || len(mutations) != 0 {
						t.Fatalf("error=%v writes=%v", err, mutations)
					}
				case "cancelled":
					if !errors.Is(err, context.Canceled) || len(mutations) != 0 {
						t.Fatalf("error=%v writes=%v", err, mutations)
					}
				case "reuse-after-stop":
					if !errors.Is(err, ErrOwnershipConflict) || len(mutations) != 1 {
						t.Fatalf("error=%v writes=%v", err, mutations)
					}
				case "stop-failure":
					if err == nil || len(mutations) != after {
						t.Fatalf("error=%v writes=%v", err, mutations)
					}
				default:
					if err != nil || len(mutations) != 2 {
						t.Fatalf("error=%v writes=%v", err, mutations)
					}
				}
				for _, mutation := range mutations {
					if !strings.Contains(mutation, "/containers/captured-id") {
						t.Fatalf("name targeted: %s", mutation)
					}
				}
			})
		}
	}
}
