package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// A container that does not start is removed, unless the data of the one it
// replaces is only on it: that one is stopped and stays.
func TestContainerThatDoesNotStart(t *testing.T) {
	data := []config.VolumeMount{{Type: "volume", Source: "data", Target: "/data"}}
	no := errors.New("no")
	for name, tc := range map[string]struct {
		svc        config.Service
		refuse     error // of BeforeStart
		kept, asks bool  // asks the engine for a start
	}{
		"plain":                    {asks: true},
		"has data":                 {svc: config.Service{CarriedVolumes: data}, kept: true, asks: true},
		"the old one has it too":   {svc: config.Service{CarriedVolumes: data, CarriedHeld: true}, asks: true},
		"refused before":           {refuse: no},
		"refused before, has data": {svc: config.Service{CarriedVolumes: data}, refuse: no, kept: true},
	} {
		for _, adapter := range []string{"docker", "podman"} {
			t.Run(adapter+" "+name, func(t *testing.T) {
				var started, stopped, removed bool
				engine := guardrailAdapterRaw(t, adapter, contextTransport(func(r *http.Request) (*http.Response, error) {
					switch {
					case strings.HasSuffix(r.URL.Path, "/containers/create"):
						return contextResponse(r, http.StatusCreated, `{"Id":"created-container-id"}`), nil
					case strings.HasSuffix(r.URL.Path, "/start"):
						started = true
						return contextResponse(r, http.StatusInternalServerError, `{"message":"no start","cause":"no start","response":500}`), nil
					case strings.HasSuffix(r.URL.Path, "/stop"):
						stopped = true
					case r.Method == http.MethodDelete:
						removed = true
						return contextResponse(r, http.StatusOK, `[]`), nil
					case strings.HasSuffix(r.URL.Path, "/json"):
						return contextResponse(r, http.StatusOK, `{"State":{"Running":false}}`), nil
					}
					return contextResponse(r, http.StatusNoContent, ""), nil
				}))
				svc := tc.svc
				svc.Image = "busybox"
				_, err := engine.StartService(context.Background(), "app", &svc, "stack", StartOptions{BeforeStart: func(_ context.Context, id string) error {
					if id != "created-container-id" {
						t.Errorf("asked about %q", id)
					}
					return tc.refuse
				}})
				if err == nil || errors.As(err, new(*KeptError)) != tc.kept || tc.refuse != nil && !errors.Is(err, tc.refuse) {
					t.Error(err)
				}
				if started != tc.asks || stopped != tc.kept || removed == tc.kept {
					t.Errorf("started %v, stopped %v, removed %v", started, stopped, removed)
				}
			})
		}
	}
}
