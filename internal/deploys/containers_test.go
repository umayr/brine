package deploys

import (
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
)

func TestServiceOf(t *testing.T) {
	t.Parallel()
	if got := ServiceOf(engine.ContainerInfo{Name: "ingest-worker-3", Labels: map[string]string{"dill.service": "worker"}}, "ingest"); got != "worker" {
		t.Errorf("label service = %q", got)
	}
	if got := ServiceOf(engine.ContainerInfo{Name: "ingest-api-12"}, "ingest"); got != "api" {
		t.Errorf("derived service = %q", got)
	}
}

func TestReplicasSortByNumber(t *testing.T) {
	t.Parallel()
	names := []string{"web-worker-10", "web-worker-2", "web-db", "web-worker-1", "web-worker-019", "web-worker", "2", "10"}
	slices.SortFunc(names, CompareNames)
	if got := strings.Join(names, " "); got != "2 10 web-db web-worker web-worker-1 web-worker-2 web-worker-10 web-worker-019" {
		t.Error(got)
	}
}
