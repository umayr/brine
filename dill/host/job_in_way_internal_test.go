//go:build linux || darwin

package host

import (
	"slices"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// No request recreates a network or volume without taking the stack away, so
// what counts for one is held here.
func TestARunInTheWayOfStorage(t *testing.T) {
	use := runUse{container: "job", networks: []string{"app"}, mounts: []config.VolumeMount{
		{Type: "volume", Source: "app_data", ReadOnly: true},
		{Type: "bind", Source: "/srv/app"},
	}}
	for _, row := range []struct {
		resource Resource
		in       bool
	}{
		{Resource{Kind: Network, Name: "app"}, true},
		{Resource{Kind: Network, Name: "app-2"}, false},
		{Resource{Kind: Volume, Name: "app_data"}, true},
		{Resource{Kind: Volume, Name: "app_other"}, false},
		{Resource{Kind: Volume, Name: "/srv/app"}, false}, // a folder is no volume
	} {
		var want []Resource
		if row.in {
			want = []Resource{row.resource}
		}
		if got := (touched{storage: []Resource{row.resource}}).inWay("report", use); !slices.Equal(got, want) {
			t.Errorf("%+v: %+v", row.resource, got)
		}
		if got := (touched{storage: []Resource{row.resource}}).inWay("report", runUse{}); got != nil {
			t.Errorf("%+v holds back a container that is gone: %+v", row.resource, got)
		}
	}
}

// A setting this version does not know lets a deployment do nothing.
func TestOnDeployUnknownIsNeverStopped(t *testing.T) {
	if got := stricter(JobRestart, "later"); got != JobWait {
		t.Fatal(got)
	}
	if got := stricter(JobRestart, ""); got != JobAsk {
		t.Fatal(got)
	}
	run := []PlanRun{{Run: "a", Job: "report", OnDeploy: "later"}}
	if err := mayStop(run, []string{"a"}, nil); err == nil {
		t.Fatal("stopped")
	}
}
