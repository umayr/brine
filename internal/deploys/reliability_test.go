package deploys

import (
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// storageRig is a stack on a paired host whose agent checks storage.
func storageRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	testutil.OK(t, r.stacks.SetHost("web", "h1"))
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

// A stop that Brine sent explains a kill, for the services of that stack only.
func TestMarkedByBrinesOwnStop(t *testing.T) {
	r := storageRig(t)
	r.deploy(t)
	list := []engine.ContainerInfo{
		{Name: "web", Stack: "web", State: "exited", Status: "Exited (137) 1 minute ago"},
		{Name: "big", Stack: "web", State: "exited", Status: "Exited (137) 1 minute ago", Killed: engine.KilledByMemory},
		{Name: "crash", Stack: "web", State: "exited", Status: "Exited (1) 1 minute ago"},
		{Name: "job", Stack: "web", State: "exited", Status: "Exited (137) 1 minute ago", Labels: map[string]string{"dill.job-name": "dump"}},
		{Name: "other", Stack: "other", State: "exited", Status: "Exited (137) 1 minute ago"},
	}
	says := func() (out []string) {
		for _, c := range r.MarkedOn("h1", []*store.Stack{r.stack(t)}, list) {
			_, wrong := ContainerSays(c)
			out = append(out, wrong)
		}
		return out
	}
	if got := says(); !slices.Equal(got, []string{"killed", "crashed", "crashed", "killed", "killed"}) {
		t.Fatal("deployed:", got)
	}
	if _, err := r.Run(t.Context(), "web", "admin", hostdeploy.ActionStop, "", nil); err != nil {
		t.Fatal(err)
	}
	if got := says(); !slices.Equal(got, []string{"", "crashed", "crashed", "killed", "killed"}) {
		t.Fatal("stopped:", got)
	}
	if here := r.MarkedOn("", []*store.Stack{r.stack(t)}, list); here[0].Killed != "" {
		t.Error("the stack is on another host")
	}
	if list[0].Killed != "" {
		t.Error("the list it was given changed")
	}
}

func TestAgentSourceIsNotKept(t *testing.T) {
	r := storageRig(t)
	r.deploy(t)
	testutil.OK(t, r.stacks.MarkAgentSource("web", ""))
	if _, err := r.MayKeep(t.Context(), r.stack(t)); err == nil {
		t.Error("an unreviewed source may be started")
	}
}
