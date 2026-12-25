package hostengine_test

import (
	"testing"

	"github.com/umayr/brine/internal/enginefake"
)

// Which stack Dill made a volume for is read from its labels, on this machine
// and through the agent alike, and no other label travels.
func TestVolumeStacksTravelThroughTheAgent(t *testing.T) {
	r := newRig(t)
	if r.fake == nil {
		t.Skip("needs the engine fake")
	}
	r.fake.Set(func(f *enginefake.Engine) {
		f.Volumes = `{"Volumes":[
			{"Name":"web_data","Labels":{"dill.managed":"true","dill.stack":"web"}},
			{"Name":"web_compose","Labels":{"dill.stack":"web"}},
			{"Name":"plain"}]}`
	})
	for side, inventory := range map[string]func() (map[string]string, bool){
		"local": func() (map[string]string, bool) {
			got := r.local.ReadResourceInventory(t.Context())
			out := map[string]string{}
			for _, v := range got.Volumes {
				out[v.Name] = v.Stack
			}
			return out, got.Volumes != nil
		},
		"paired": func() (map[string]string, bool) {
			got := r.remote.ReadResourceInventory(t.Context())
			out := map[string]string{}
			for _, v := range got.Volumes {
				out[v.Name] = v.Stack
			}
			return out, got.Volumes != nil
		},
	} {
		stacks, reported := inventory()
		if !reported || len(stacks) != 3 || stacks["web_data"] != "web" || stacks["web_compose"] != "" || stacks["plain"] != "" {
			t.Errorf("%s: %v %v", side, stacks, reported)
		}
	}
}
