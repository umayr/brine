package plan

import (
	"bytes"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestCarriedVolumes(t *testing.T) {
	data := config.VolumeMount{Type: "volume", Source: "abc", Target: "/data"}
	live := &orchestrator.LiveConfig{AnonymousVolumes: []config.VolumeMount{data}}
	mounted := &config.Service{
		DeclaredVolumes: map[string]config.VolumeDeclaration{},
		Secrets:         []config.SecretGrant{{Target: "/data/"}},
	}
	got, err := orchestrator.CarriedVolumes(&config.Service{}, live)
	if err != nil || len(got) != 1 || got[0].Source != "abc" {
		t.Fatal(got, err)
	}
	// What the recipe mounts at the path takes it over.
	if got, err := orchestrator.CarriedVolumes(mounted, live); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if _, err := orchestrator.CarriedVolumes(&config.Service{}, &orchestrator.LiveConfig{VolumesUnread: true}); err == nil {
		t.Fatal("unread volumes must refuse")
	}
	var out bytes.Buffer
	p := &Plan{Changes: []Change{
		{Service: "a", Kind: KindRecreate, Kept: []KeptVolume{{Name: "abc", Target: "/data"}}},
		{Service: "b", Kind: KindNoop, Kept: []KeptVolume{{Name: "def", Target: "/data"}}},
	}}
	if err := Render(p, &out); err != nil || !strings.Contains(out.String(), "keeps data volume abc at /data") || strings.Contains(out.String(), "def") {
		t.Fatal(err, out.String())
	}
	out.Reset()
	if err := RenderJSON(p, &out); err != nil || !strings.Contains(out.String(), `"name": "abc"`) || strings.Contains(out.String(), "def") {
		t.Fatal(err, out.String())
	}
}
