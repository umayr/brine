package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A checked down of a stack with no recipe orders what it compared by the
// engine's record of shared networks, not by name alone.
func TestOrderedResourcesPutsNetworkConsumersFirst(t *testing.T) {
	intent := &orchestrator.RemovalIntent{
		Resources:      []orchestrator.OwnedResource{{Name: "s_web", ID: "b"}, {Name: "s_vpn", ID: "a"}},
		SharedNetworks: map[string]string{"b": "a"},
	}
	got := orderedResources(nil, intent)
	if len(got) != 2 || got[0].ID != "b" || got[1].ID != "a" {
		t.Fatal(got)
	}
}

// networkedEngine has declared networks besides the stack's own.
type networkedEngine struct{ *fakeEngine }

func (networkedEngine) ListStackNetworks(context.Context, string) ([]string, error) {
	return []string{"app_back", "app_front"}, nil
}

func TestDownNamesTheDeclaredNetworksItKeeps(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"down"}, []string{"app_back", "app_front", "network kept"}},
		{[]string{"down", "--dry-run"}, []string{"would keep network app_back", "would keep network app_front"}},
	} {
		cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "example/web:1"}}}
		withTestRuntime(t, networkedEngine{newFakeEngine()}, cfg, func() {
			stdout, stderr, err := captureCommand(t, "", func() error { return run(tc.args) })
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(stdout+stderr, want) {
					t.Errorf("%v: no %q in %q", tc.args, want, stdout+stderr)
				}
			}
		})
	}
}

// unlistableEngine cannot list its networks.
type unlistableEngine struct{ *fakeEngine }

func (unlistableEngine) ListStackNetworks(context.Context, string) ([]string, error) {
	return nil, errors.New("synthetic listing failure")
}

// The listing is information after a down, and the whole answer of a dry run.
func TestDownWhoseNetworksCannotBeListed(t *testing.T) {
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{"web": {Image: "example/web:1"}}}
	for args, fails := range map[string]bool{"down": false, "down --quiet": false, "down --dry-run": true} {
		withTestRuntime(t, unlistableEngine{newFakeEngine()}, cfg, func() {
			_, _, err := captureCommand(t, "", func() error { return run(strings.Fields(args)) })
			if (err != nil) != fails {
				t.Errorf("%s: %v", args, err)
			}
		})
	}
}
