package config

import (
	"slices"
	"testing"
)

// The schedule of a save is no part of what a running stack carries: the config
// hash of a service, with secrets or without, and its digest of down hooks.
func TestASaveScheduleChangesNoDigestOfTheStack(t *testing.T) {
	t.Parallel()
	every := GracePeriod(3600)
	snapshot := &Snapshot{Image: "tool", Save: []string{"dump"}, Keep: SnapshotKeep{Count: 1}}
	plain := &Service{Image: "db", Snapshot: snapshot, Hooks: &LifecycleHooks{BeforeDown: []Hook{{Job: "stop"}}}}
	cfg := &DillConfig{Services: map[string]*Service{"db": plain}, Jobs: map[string]*Job{"stop": {Image: "db"}}}
	secret := &Service{Image: "db", Snapshot: snapshot,
		Secrets: []SecretGrant{{Name: "token", Target: "/run/secrets/token", Mode: 0400}}}
	resolved := []ResolvedSecret{{Name: "token", Source: "file", Revision: "f1", Target: "/run/secrets/token", Mode: 0400}}
	var first []string
	for _, schedule := range []*Schedule{nil, {At: "03:00"}, {Every: &every, Zone: "Europe/Berlin"}} {
		snapshot.Schedule = schedule
		hash, err := ServiceConfigHash("app", "db", plain)
		if err != nil {
			t.Fatal(err)
		}
		with, err := SecretServiceConfigHash("app", "db", secret, "lab", resolved)
		if err != nil {
			t.Fatal(err)
		}
		down, err := DownHookDigest(cfg, "db")
		if err != nil || down == "" {
			t.Fatal(down, err)
		}
		if got := []string{hash, with, down}; first == nil {
			first = got
		} else if !slices.Equal(got, first) {
			t.Errorf("%+v: %v, without a schedule %v", schedule, got, first)
		}
	}
}
