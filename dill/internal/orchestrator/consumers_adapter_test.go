package orchestrator

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestAdaptersListWhoUsesAnothersNetwork(t *testing.T) {
	for _, adapter := range []string{"docker", "podman"} {
		for _, unreadable := range []bool{false, true} {
			engine := guardrailAdapter(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case unreadable && (adapter == "docker" || !strings.HasSuffix(r.URL.Path, "/containers/json")):
					return contextResponse(r, 500, `{"message":"cannot read","response":500}`), nil
				case strings.HasSuffix(r.URL.Path, "/containers/json") && adapter == "docker":
					return contextResponse(r, 200, `[{"Id":"a","Names":["/web"],"HostConfig":{"NetworkMode":"container:v"}},{"Id":"v","Names":["/vpn"],"HostConfig":{"NetworkMode":"bridge"}}]`), nil
				case strings.HasSuffix(r.URL.Path, "/containers/json"):
					return contextResponse(r, 200, `[{"Id":"a","Names":["web"]},{"Id":"v","Names":["vpn"]}]`), nil
				case strings.HasSuffix(r.URL.Path, "/containers/a/json"):
					return contextResponse(r, 200, `{"Id":"a","HostConfig":{"NetworkMode":"container:v"}}`), nil
				default:
					return contextResponse(r, 200, `{"Id":"v","HostConfig":{"NetworkMode":"bridge"}}`), nil
				}
			}))
			got, err := engine.(interface {
				NetworkConsumers(context.Context) ([]NetworkConsumer, error)
			}).NetworkConsumers(context.Background())
			if unreadable {
				if err == nil || adapter == "podman" && !strings.Contains(err.Error(), `"web"`) {
					t.Error(adapter, "unreadable:", err)
				}
				continue
			}
			if want := []NetworkConsumer{{ID: "a", Name: "web", Owner: "v"}}; err != nil || !reflect.DeepEqual(got, want) {
				t.Error(adapter, got, err)
			}
		}
	}
}
