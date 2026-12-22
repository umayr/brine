package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// --delete-volumes is off by default, names each volume before anything is
// done, and deletes none while a container of the stack is left.
func TestTeardownDeleteVolumes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		stdin   string
		failure error
		deleted bool
		want    string
	}{
		{name: "off by default", args: []string{"teardown", "--yes"}},
		{name: "declined", args: []string{"teardown", "--delete-volumes"}, stdin: "n\n", want: "DELETE volume vol and its data, which cannot be undone"},
		{name: "dry run", args: []string{"teardown", "--delete-volumes", "--dry-run"}, want: "would DELETE volume vol"},
		{name: "confirmed", args: []string{"teardown", "--delete-volumes", "--yes"}, deleted: true, want: "volume removed"},
		{name: "a container stays", args: []string{"teardown", "--delete-volumes", "--yes"}, failure: errors.New("denied"), want: "a container of the stack was not removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &failingLifecycleEngine{fakeEngine: newFakeEngine(), failure: tc.failure}
			f.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
			withTestRuntime(t, f, testConfig(), func() {
				stdout, stderr, _ := captureCommand(t, tc.stdin, func() error { return run(tc.args) })
				if got := slices.Contains(f.calls, "volume vol"); got != tc.deleted {
					t.Errorf("volume deleted %t: %v", got, f.calls)
				}
				if !strings.Contains(stdout+stderr, tc.want) {
					t.Errorf("want %q in %q %q", tc.want, stdout, stderr)
				}
			})
		})
	}
}
