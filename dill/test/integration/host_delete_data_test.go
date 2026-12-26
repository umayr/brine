//go:build integration

package integration

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// change is what a plan does with a resource.
func change(p host.Plan, kind host.ResourceKind, name string) host.Change {
	for _, c := range p.Changes {
		if c.Resource.Kind == kind && c.Resource.Name == name {
			return c
		}
	}
	return host.Change{}
}

// volume makes a volume outside Dill, with a file in it.
func (f *applyFixture) volume(t *testing.T, name string, labels ...string) {
	t.Helper()
	args := []string{"volume", "create"}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	runEngine(t, f.env, append(args, name)...)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "volume", "rm", name).Run() })
	runEngine(t, f.env, "run", "--rm", "-v", name+":/v", applyImage, "sh", "-c", "echo kept > /v/f")
}

func (f *applyFixture) holds(t *testing.T, volume string) {
	t.Helper()
	if !volumeExists(t, f.env, volume) {
		t.Fatalf("volume %s is gone", volume)
	}
	if got := runEngine(t, f.env, "run", "--rm", "-v", volume+":/v", applyImage, "cat", "/v/f"); got != "kept" {
		t.Fatalf("volume %s holds %q", volume, got)
	}
}

// A teardown that deletes data removes the volumes it listed and nothing else.
func TestHostApplyTeardownDeletesData(t *testing.T) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "data") // a teardown removes it
	outside, ghost := f.stack+"-outside", f.stack+"_ghost"
	f.volume(t, outside)
	f.volume(t, ghost, "dill.managed=true", "dill.stack="+f.stack)
	write := `image = "` + image + `"; pullPolicy = "never"; command = List("sh", "-c", "echo kept | tee /data/f /cache/f /old/f >/dev/null; trap 'exit 0' TERM; while true; do sleep 1; done"); mounts { new VolumeMount { volume = "data"; target = "/data" }; new VolumeMount { volume = "cache"; target = "/cache" }; new VolumeMount { volume = "old"; target = "/old" } }`
	f.recipeWith(fmt.Sprintf(`volumes { ["data"] {}; ["cache"] {}; ["old"] { ownership = "external"; engineName = %q } };`, outside), map[string]string{"web": write})
	f.up(t)
	data, cache := f.stack+"_data", f.stack+"_cache"
	for _, name := range []string{data, cache} {
		t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "volume", "rm", name).Run() })
	}
	// A stopped container of someone else has the cache.
	other := f.stack + "-other"
	runEngine(t, f.env, "create", "--name", other, "-v", cache+":/v", applyImage, "true")
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "rm", "-f", other).Run() })

	// Without the option every volume stays, and the plan deletes none.
	tear := f.removal(host.Teardown, true)
	if c := change(f.plan(tear), host.Volume, data); c.Verb != host.VerbKeep {
		t.Fatal("plain teardown", c)
	}
	tear.DeleteVolumes = true
	p := f.plan(tear)
	for name, want := range map[string]string{cache: "in use by " + other, outside: "external", ghost: "not in the recipe"} {
		if c := change(p, host.Volume, name); c.Verb != host.VerbKeep || !strings.Contains(c.Detail, want) {
			t.Fatal(name, c)
		}
	}
	if c := change(p, host.Volume, data); c.Verb != host.VerbRemove {
		t.Fatal(data, c)
	}

	// A container that took the volume after the review keeps it.
	late := f.stack + "-late"
	runEngine(t, f.env, "create", "--name", late, "-v", data+":/v", applyImage, "true")
	if res, err := f.apply(tear, p); err == nil || res.Outcome == host.OutcomeSucceeded {
		t.Fatal("a volume that was taken after the review:", err, res)
	}
	f.holds(t, data)
	runEngine(t, f.env, "rm", "-f", late)

	res, err := f.apply(tear, f.plan(tear))
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("teardown:", err, failureDetail(err), res)
	}
	if got := resultOf(res, host.Volume, data); got == nil || got.State != host.ResourceDone || volumeExists(t, f.env, data) {
		t.Fatal(data, got)
	}
	if got := resultOf(res, host.Network, f.stack); got == nil || got.State != host.ResourceDone {
		t.Fatal("network", got)
	}
	for _, name := range []string{cache, outside, ghost} {
		if got := resultOf(res, host.Volume, name); got == nil || got.State != host.ResourceKept {
			t.Fatal(name, got)
		}
		f.holds(t, name)
	}
}

// Podman also finds a volume by the start of its name, so one that another's
// name continues is not deleted there.
func TestHostApplyTeardownKeepsLookalikes(t *testing.T) {
	f := newApplyFixture(t)
	image := f.madeImage(t, "like")
	f.recipeWith(`volumes { ["data"] {} };`, map[string]string{"web": `image = "` + image + `"; pullPolicy = "never"; command = List("sh", "-c", "echo kept > /data/f; trap 'exit 0' TERM; while true; do sleep 1; done"); mounts { new VolumeMount { volume = "data"; target = "/data" } }`})
	f.up(t)
	data := f.stack + "_data"
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(f.env), "volume", "rm", data).Run() })
	f.volume(t, data+"_backup")
	tear := f.removal(host.Teardown, true)
	tear.DeleteVolumes = true
	p := f.plan(tear)
	want := host.VerbRemove
	if f.env == "podman" {
		want = host.VerbKeep
	}
	if c := change(p, host.Volume, data); c.Verb != want {
		t.Fatal(c)
	}
	res, err := f.apply(tear, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("teardown:", err, failureDetail(err), res)
	}
	f.holds(t, data+"_backup")
	if volumeExists(t, f.env, data) != (f.env == "podman") {
		t.Fatal("the wrong thing happened to", data)
	}
}
