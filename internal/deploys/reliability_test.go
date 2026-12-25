package deploys

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

// storageRig is a stack on a paired host whose agent checks storage.
func storageRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	if err := r.stacks.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	r.host.Actions = []string{"up", "start", "stop", "restart", "recover"}
	r.host.Features = []agentapi.Feature{agentapi.Feature_FEATURE_STORAGE}
	return r
}

// Brine starts and restarts by itself only what a person deployed, did not stop
// and could restart now.
func TestMayKeep(t *testing.T) {
	r := storageRig(t)
	ask := func(action hostdeploy.Action) {
		t.Helper()
		if _, err := r.Run(t.Context(), "web", "admin", action, "", nil); err != nil {
			t.Fatal(action, err)
		}
	}
	may := func() error { _, err := r.MayKeep(t.Context(), r.stack(t)); return err }
	if err := may(); !errors.Is(err, errNeverDeployed) {
		t.Fatal("never deployed:", err)
	}
	r.deploy(t)
	if err := may(); err != nil {
		t.Fatal("deployed:", err)
	}
	applies := r.host.Applies
	if err := r.Keep(t.Context(), "web", hostdeploy.ActionRestart, []string{"web"}); err != nil || r.host.Applies != applies+1 {
		t.Fatal("restart:", err)
	}
	if err := may(); err != nil {
		t.Fatal("after its own restart:", err)
	}

	r.host.Features = nil
	if err := may(); !errors.Is(err, errNoStorageCheck) {
		t.Error("an older agent:", err)
	}
	r.host.Features = []agentapi.Feature{agentapi.Feature_FEATURE_STORAGE}
	r.Requests.Moving = func(string) error { return hostdeploy.ErrStackMoving }
	if err := may(); !errors.Is(err, hostdeploy.ErrStackMoving) {
		t.Error("moving:", err)
	}
	r.Requests.Moving = hosttest.NotMoving

	ask(hostdeploy.ActionStop)
	if err := may(); !errors.Is(err, ErrStoppedByPerson) {
		t.Error("stopped:", err)
	}
	r.deploy(t)
	r.host.Outcome = "unknown"
	ask(hostdeploy.ActionRestart)
	if err := may(); !errors.Is(err, errUnresolved) {
		t.Error("unknown outcome:", err)
	}
}

func TestAgentSourceIsNotKept(t *testing.T) {
	r := storageRig(t)
	r.deploy(t)
	if err := r.stacks.MarkAgentSource("web", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.MayKeep(t.Context(), r.stack(t)); err == nil {
		t.Error("an unreviewed source may be started")
	}
}
