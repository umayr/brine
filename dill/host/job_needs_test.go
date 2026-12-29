package host_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A job that asks for a device and nothing else is told to its reviewer,
// however it is run, and so is a change of only its devices, networks or host
// names.
func TestValidateListsWhatAJobAsks(t *testing.T) {
	t.Parallel()
	contents, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	needs := func(job, hooks string) []string {
		t.Helper()
		root := project(t, map[string]string{"dill.pkl": string(contents), "compose.pkl": `amends "dill.pkl"
name = "app"; engine = "docker"
networks { ["back"] {}; ["front"] {} }
jobs { ["a"] { image = "job:1"; command { "true" }; ` + job + ` } }
services { ["web"] { image = "b:1"; restart = "no"; ` + hooks + ` } }
`})
		got := validate(t, root, "compose.pkl", nil, nil)
		if !got.Valid {
			t.Fatal(got.Reason, got.Detail)
		}
		var out []string
		for _, n := range got.Needs {
			if n.Workload == "job a" && n.Kind != host.NeedJob && n.Kind != host.NeedImage {
				out = append(out, string(n.Kind)+"|"+n.Value)
			}
		}
		return out
	}
	const device = `devices { new { hostPath = "/dev/fuse" } }`
	for name, c := range map[string]struct {
		job, hooks string
		want       []string
	}{
		"job":    {job: device, want: []string{"device|/dev/fuse (rwm)"}},
		"manual": {job: device + `; trigger = "manual"`, want: []string{"device|/dev/fuse (rwm)"}},
		"check": {job: `devices { new { hostPath = "/dev/fuse"; permissions = "r" } }`,
			hooks: `hooks { check { "a" } }`, want: []string{"device|/dev/fuse (r)"}},
		"other device": {job: `devices { new { hostPath = "/dev/null" } }`, want: []string{"device|/dev/null (rwm)"}},
		"network":      {job: `networks { ["back"] {} }`, want: []string{"network|back"}},
		"other network": {job: `networks { ["front"] { aliases { "tool" } } }`,
			want: []string{"network|front (as tool)"}},
		"host name":    {job: `extraHosts { new { hostname = "db"; address = "10.0.0.1" } }`, want: []string{"extra-host|db:10.0.0.1"}},
		"host address": {job: `extraHosts { new { hostname = "db"; address = "10.0.0.2" } }`, want: []string{"extra-host|db:10.0.0.2"}},
	} {
		if got := needs(c.job, c.hooks); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The plan of a job says which devices, networks and host names it runs with,
// and a change of one of them is another plan.
func TestJobPlanTellsItsDevicesNetworksAndHosts(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, nil)
	plan := func(settings string) (string, string) {
		t.Helper()
		r.write(r.root, "app/main.pkl", `amends "../dill.pkl"
engine = "docker"
networks { ["back"] {}; ["front"] {} }
jobs { ["a"] { image = "busybox"; command { "true" }; trigger = "manual"; `+settings+` } }
services { ["web"] { image = "busybox"; restart = "no" } }
`)
		request := r.request()
		request.Action, request.JobName, request.Recipe.ShipBinds = host.Job, "a", false
		got, err := r.h.Plan(context.Background(), request)
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		if len(got.Changes) != 1 {
			t.Fatalf("changes: %+v", got.Changes)
		}
		var fields []string
		for _, f := range got.Changes[0].Fields {
			fields = append(fields, f.Name+"="+f.After)
		}
		return strings.Join(fields, " "), got.Digest
	}
	seen := map[string]bool{}
	for _, c := range []struct{ settings, want string }{
		{``, ""},
		{`devices { new { hostPath = "/dev/fuse" } }`, "devices=/dev/fuse:/dev/fuse:rwm"},
		{`devices { new { hostPath = "/dev/null" } }`, "devices=/dev/null:/dev/null:rwm"},
		{`networks { ["back"] {} }`, "networks=back"},
		{`networks { ["front"] {} }`, "networks=front"},
		{`extraHosts { new { hostname = "db"; address = "10.0.0.1" } }`, "extraHosts=db:10.0.0.1"},
		{`extraHosts { new { hostname = "db"; address = "10.0.0.2" } }`, "extraHosts=db:10.0.0.2"},
	} {
		got, digest := plan(c.settings)
		if got != c.want || seen[digest] {
			t.Errorf("%s: %q, want %q, digest repeated %v", c.settings, got, c.want, seen[digest])
		}
		seen[digest] = true
	}
}
