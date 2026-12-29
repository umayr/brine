package main

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// A dry run of pull names what would be pulled, in service order, and downloads
// nothing.
func TestPullDryRunPullsNothing(t *testing.T) {
	cfg := testConfig()
	cfg.Services = map[string]*config.Service{
		"web":    {Image: "example/web:1"},
		"db":     {Image: "example/db:1"},
		"cache":  {Image: "example/cache:1", PullPolicy: "always"},
		"pinned": {Image: "example/local:1", PullPolicy: "never"},
	}
	fake := newFakeEngine()
	const want = "would pull example/cache:1 for cache\nwould pull example/db:1 for db\nwould pull example/web:1 for web\n"
	withTestRuntime(t, fake, cfg, func() {
		for _, args := range [][]string{{"pull", "--dry-run"}, {"--dry-run", "pull"}, {"pull", "--dry-run", "--quiet"}} {
			out, _, err := captureCommand(t, "", func() error { return run(args) })
			expected := want
			if args[len(args)-1] == "--quiet" {
				expected = ""
			}
			if err != nil || out != expected || len(fake.pulled) != 0 {
				t.Errorf("%v: %v, output %q, pulled %v", args, err, out, fake.pulled)
			}
		}
	})
}

// wait changes nothing, so it takes no dry run rather than ignoring one.
func TestWaitRefusesDryRun(t *testing.T) {
	withTestRuntime(t, newFakeEngine(), testConfig(), func() {
		for _, args := range [][]string{{"wait", "--dry-run"}, {"--dry-run", "wait"}} {
			_, _, err := captureCommand(t, "", func() error { return run(append(args, "--timeout", "1ms")) })
			if usage := (usageError{}); !errors.As(err, &usage) {
				t.Errorf("%v: %v", args, err)
			}
		}
		if err := runWait(context.Background(), commandOptions{ConfigFile: "compose.pkl", DryRun: true}, nil); exitCodeFor(err) != 2 {
			t.Errorf("dry run accepted: %v", err)
		}
	})
}
