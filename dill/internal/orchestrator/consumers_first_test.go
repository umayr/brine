package orchestrator

import (
	"context"
	"slices"
	"testing"
)

type sharedRemoval struct{ RemovalEngine }

func (sharedRemoval) InspectConfig(_ context.Context, name string) (*LiveConfig, error) {
	live := &LiveConfig{ID: "id-" + name, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "s", "dill.service": name}}
	if name == "web" {
		live.NetworkMode = "container:id-vpn"
	}
	return live, nil
}

// rm and up --prune remove in the order captured, so an owner named first must
// still come after its consumer.
func TestCapturedRemovalPutsNetworkConsumersFirst(t *testing.T) {
	intent, err := CaptureRemovalIntent(context.Background(), sharedRemoval{}, "s", []RemovalTarget{{Name: "db"}, {Name: "vpn"}, {Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range intent.Resources {
		got = append(got, r.Name)
	}
	if len(got) != 3 || got[0] != "web" || got[1] != "db" || got[2] != "vpn" {
		t.Fatal(got)
	}
}

func TestConsumersFirst(t *testing.T) {
	owner := OwnedResource{Name: "s_vpn", ID: "a"}
	web := OwnedResource{Name: "s_web", ID: "b"}
	deep := OwnedResource{Name: "s_deep", ID: "c"}
	other := OwnedResource{Name: "s_other", ID: "d"}
	resources := []OwnedResource{owner, other, web, deep}
	consumersFirst(resources, map[string]*LiveConfig{
		"b": {NetworkMode: "container:a"},
		"c": {NetworkMode: "container:s_web"},
		"d": {NetworkMode: "bridge"},
	})
	var got []string
	for _, r := range resources {
		got = append(got, r.Name)
	}
	if !slices.Equal(got, []string{"s_deep", "s_web", "s_vpn", "s_other"}) {
		t.Fatal(got)
	}
}
