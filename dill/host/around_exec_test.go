package host_test

import (
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A hook job that runs in a service's container is marked: it has no image that
// a consumer could look for.
func TestAPlanMarksJobsRunInAService(t *testing.T) {
	t.Parallel()
	r := canStopRig(t, aroundRecipe)
	r.traced(nil)
	hooks := r.planOf(r.action(host.Restart)).Hooks
	if len(hooks) == 0 {
		t.Fatal("no hooks")
	}
	for _, h := range hooks {
		if !h.Exec {
			t.Errorf("%s %s is not marked", h.Phase, h.Job)
		}
	}
}
