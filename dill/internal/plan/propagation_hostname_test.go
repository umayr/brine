package plan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func propagationFixture(propagation string) *config.Service {
	p := ""
	if propagation != "" {
		p = `,"propagation":"` + propagation + `"`
	}
	return &config.Service{Image: "app:1", BaseDir: "/b", Hostname: "web.lan", Mounts: []json.RawMessage{
		json.RawMessage(`{"type":"bind","source":"/srv","target":"/data","readOnly":true` + p + `}`),
	}}
}

func matchingPropagation(t *testing.T, svc *config.Service, reported string) *orchestrator.LiveConfig {
	live := matching(t, svc)
	live.MountsKnown, live.Hostname = true, svc.Hostname
	live.Volumes = []config.VolumeMount{{Type: "bind", Source: "/srv", Target: "/data", ReadOnly: true, Propagation: reported}}
	return live
}

func TestPropagationAndHostnameDrift(t *testing.T) {
	svc := propagationFixture("rslave")
	if diffs, err := diffConfigs("app", svc, matchingPropagation(t, svc, "rslave"), "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("matching container reports drift: %+v, %v", diffs, err)
	}
	diffs, err := diffConfigs("app", svc, matchingPropagation(t, svc, "rprivate"), "", "stack")
	if err != nil || len(diffs) != 1 || diffs[0].Field != "volume./data" || !strings.HasSuffix(diffs[0].After, ":rslave") {
		t.Fatalf("propagation drift = %+v, %v", diffs, err)
	}
	live := matchingPropagation(t, svc, "rslave")
	live.Hostname = "other"
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || fieldNames(diffs) != "hostname" || diffs[0].Before != "other" || diffs[0].After != "web.lan" {
		t.Fatalf("hostname drift = %+v, %v", diffs, err)
	}
	// Hostname case is not drift.
	live = matchingPropagation(t, svc, "rslave")
	live.Hostname = "WEB.lan"
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 0 {
		t.Errorf("case reports drift: %+v, %v", diffs, err)
	}
}

func TestRelabelDrift(t *testing.T) {
	plain := propagationFixture("")
	labelled := propagationFixture("")
	labelled.Mounts = []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv/a","target":"/data","readOnly":true,"relabel":"private"}`)}
	plain.Mounts = []json.RawMessage{json.RawMessage(`{"type":"bind","source":"/srv/a","target":"/data","readOnly":true}`)}
	for _, live := range []string{"", "private"} {
		for want, svc := range map[string]*config.Service{"": plain, "private": labelled} {
			has := matchingPropagation(t, svc, "rprivate")
			has.Volumes[0].Source, has.Volumes[0].Relabel, has.RelabelKnown = "/srv/a", live, true
			diffs, err := diffConfigs("app", svc, has, "", "stack")
			if err != nil || (len(diffs) == 0) != (live == want) || len(diffs) > 0 && diffs[0].Field != "volume./data" {
				t.Errorf("container %q, recipe %q: %+v, %v", live, want, diffs, err)
			}
		}
	}
	// Podman does not say, so a plan must not show a change that is always there.
	has := matchingPropagation(t, labelled, "rprivate")
	has.Volumes[0].Source = "/srv/a"
	if diffs, err := diffConfigs("app", labelled, has, "", "stack"); err != nil || len(diffs) != 0 {
		t.Errorf("not reported: %+v, %v", diffs, err)
	}
}

// An unset propagation is the engine default, however an engine spells it.
func TestUnsetPropagationAndHostnameAreNotDrift(t *testing.T) {
	svc := propagationFixture("")
	svc.Hostname = ""
	for _, reported := range []string{"", "rprivate"} {
		live := matchingPropagation(t, svc, reported)
		live.Hostname = "0123456789ab" // the engine reports the container ID when none is set
		if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 0 {
			t.Errorf("reported %q: %+v, %v", reported, diffs, err)
		}
	}
	// A declared rprivate equals the default; a different mode is drift.
	explicit := propagationFixture("rprivate")
	explicit.Hostname = ""
	if diffs, err := diffConfigs("app", explicit, matchingPropagation(t, explicit, ""), "", "stack"); err != nil || len(diffs) != 0 {
		t.Errorf("explicit rprivate: %+v, %v", diffs, err)
	}
	live := matchingPropagation(t, svc, "rshared")
	live.Hostname = "x"
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 1 {
		t.Errorf("removed propagation not detected: %+v, %v", diffs, err)
	}
}

// What the engine added by itself is not drift; what the recipe asks still is.
func TestEngineAddedPropagationIsNotDrift(t *testing.T) {
	for _, c := range []struct {
		asked string
		added bool
		drift bool
	}{
		{"", true, false},
		{"", false, true},
		{"rprivate", true, true},
		{"rshared", true, true},
		{"rslave", true, false},
	} {
		svc := propagationFixture(c.asked)
		live := matchingPropagation(t, svc, "rslave")
		live.AddedPropagation = map[string]bool{"/data": c.added}
		diffs, err := diffConfigs("app", svc, live, "", "stack")
		if err != nil || (len(diffs) != 0) != c.drift {
			t.Errorf("asked %q, added %v: %v, %v", c.asked, c.added, diffs, err)
		}
		if live.Volumes[0].Propagation != "rslave" {
			t.Fatal("the reported mount was changed")
		}
	}
}
