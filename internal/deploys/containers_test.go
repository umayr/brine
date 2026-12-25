package deploys

import (
	"testing"

	"github.com/umayr/brine/internal/engine"
)

func TestServiceOf(t *testing.T) {
	if got := ServiceOf(engine.ContainerInfo{Name: "ingest-worker-3", Labels: map[string]string{"dill.service": "worker"}}, "ingest"); got != "worker" {
		t.Errorf("label service = %q", got)
	}
	if got := ServiceOf(engine.ContainerInfo{Name: "ingest-api-12"}, "ingest"); got != "api" {
		t.Errorf("derived service = %q", got)
	}
}
