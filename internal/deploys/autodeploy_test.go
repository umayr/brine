package deploys

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestPullTimedOut(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]bool{
		"Get https://r.example/v2/: net/http: TLS handshake timeout": true,
		"dial tcp 192.0.2.1:443: i/o timeout":                        true,
		// Docker 29 with the containerd image store, from a registry that accepts and never answers.
		`failed to do request: Head "https://localhost:5000/v2/app/manifests/v1": net/http: timeout awaiting response headers`: true,
		"unauthorized: authentication required": false,
		"manifest unknown":                      false,
		// Podman 4.9, when Dill's time limit ends a pull that never answered.
		"pull localhost:5000/app:v1: failed to decode message from stream: context deadline exceeded": true,
		"denied: requested access to the resource is denied (timeout)":                                false,
		"": false,
	} {
		if got := pullTimedOut(&agentapi.DeployResult{Detail: words}); got != want {
			t.Errorf("%q: %v", words, got)
		}
	}
}
