//go:build linux || darwin

package host_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A teardown that deletes data lists every volume by name with what happens to
// it, deletes only those it lists, and only when the review still holds.
func TestTeardownDeleteVolumes(t *testing.T) {
	for _, kind := range []host.EngineKind{host.Docker, host.Podman} {
		t.Run(string(kind), func(t *testing.T) { testTeardownDeleteVolumes(t, kind) })
	}
}

func testTeardownDeleteVolumes(t *testing.T, kind host.EngineKind) {
	ctx := context.Background()
	pkl := pklOptions(t)
	fake := newFakeEngine(t)
	options := engineOptions(t, kind, fake.Socket)
	options.PklPath, options.PklCacheDir = pkl.PklPath, pkl.PklCacheDir
	h, err := host.Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	root := project(t, map[string]string{"dill.pkl": string(schema), "main.pkl": `amends "dill.pkl"
config {
  engine = "` + string(kind) + `"
  volumes {
    ["data"] {}
    ["used"] {}
    ["backups"] {}
    ["ext"] { ownership = "external"; name = "app_ext" }
  }
  services {
    ["web"] {
      image = "busybox"
      mounts {
        new VolumeMount { volume = "data"; target = "/data" }
        new VolumeMount { volume = "used"; target = "/used" }
        new VolumeMount { volume = "ext"; target = "/ext" }
      }
      snapshot {
        image = "busybox"
        save = List("true")
        keep { count = 1 }
        mounts {
          new VolumeMount { volume = "data"; target = "/data" }
          new VolumeMount { volume = "backups"; target = "/backups" }
        }
      }
    }
  }
}
`})
	own := map[string]string{"dill.managed": "true", "dill.stack": "app"}
	fake.set(func() {
		for _, name := range []string{"app_data", "app_used", "app_backups", "app_ext"} {
			fake.volumes[name] = maps.Clone(own)
		}
		fake.stopped = map[string]string{"old": "app_used"}
		fake.networks = map[string]map[string]string{"app": own}
	})
	recipe := &host.Recipe{Root: root, Entrypoint: "main.pkl"}
	request := host.Request{Action: host.Teardown, Stack: "app", Recipe: recipe, DeleteVolumes: true}
	listed := func(plan host.Plan) map[string]string {
		out := map[string]string{}
		for _, c := range plan.Changes {
			if c.Resource.Kind == host.Volume {
				out[c.Resource.Name] = string(c.Verb) + " " + c.Detail
			}
		}
		return out
	}

	// Without the option every volume is kept, and only a teardown takes it.
	plain, err := h.Plan(ctx, host.Request{Action: host.Teardown, Stack: "app", Recipe: recipe})
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	for name, got := range listed(plain) {
		if got != "keep " {
			t.Error(name, got)
		}
	}
	for _, action := range []host.Action{host.Down, host.Stop, host.Up} {
		_, err := h.Plan(ctx, host.Request{Action: action, Stack: "app", Recipe: recipe, DeleteVolumes: true})
		if reason, _ := reasonDetail(t, err); reason != host.ReasonInvalidRequest {
			t.Error(action, err)
		}
	}

	plan, err := h.Plan(ctx, request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	want := map[string]string{
		"app_data":    "remove may hold this stack's stored snapshots",
		"app_used":    "keep in use by old",
		"app_backups": "keep the recipe's snapshot commands store in it",
		"app_ext":     "keep external in the recipe",
	}
	got := listed(plan)
	delete(got, markerName(fake))
	if !maps.Equal(got, want) {
		t.Fatalf("%q", got)
	}

	// A volume made again since the review is not the reviewed one.
	fake.set(func() {
		fake.volumes["app_data"] = map[string]string{"dill.managed": "true", "dill.stack": "app", "new": "1"}
	})
	n := 0
	apply := func(plan host.Plan) (host.Result, error) {
		n++
		return h.Apply(ctx, host.ApplyRequest{RequestID: fmt.Sprintf("%032x", n), Request: request, Digest: plan.Digest}, nil)
	}
	_, err = apply(plan)
	if reason, _ := reasonDetail(t, err); reason != host.ReasonReviewChanged || len(fake.deleted) != 0 {
		t.Fatal(err, fake.deleted)
	}

	plan, err = h.Plan(ctx, request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	result, err := apply(plan)
	if err != nil || result.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, result)
	}
	if !slices.Equal(fake.deleted, []string{"network app", "app_data"}) {
		t.Fatal(fake.deleted)
	}
	recorded, err := h.Status(ctx, result.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]host.ResourceState{}
	for _, r := range recorded.Resources {
		states[r.Resource.Name] = r.State
	}
	for name, state := range map[string]host.ResourceState{"app_data": host.ResourceDone, "app_used": host.ResourceKept, "app_backups": host.ResourceKept, "app_ext": host.ResourceKept} {
		if states[name] != state {
			t.Error(name, states[name])
		}
	}
}

// markerName is the state marker, which carries no stack label and so is in no
// plan.
func markerName(f *fakeEngine) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name := range f.volumes {
		if len(name) > 11 && name[:11] == "dill-state-" {
			return name
		}
	}
	return ""
}
