package hosts

import "testing"

// listed is a Directory of which only the list is read.
type listed struct {
	Directory
	all []Host
}

func (l listed) List() []Host { return l.all }

// A host's name in an address tells it from every other host and from this
// machine, and reads back as the same host.
func TestAHostsNameInAnAddress(t *testing.T) {
	dir := listed{all: []Host{
		{ID: "h1", Name: "edge box"}, {ID: "h2", Name: "Local"}, {ID: "h3", Name: "nas"}, {ID: "h4", Name: "NAS"},
		{ID: "h5", Name: ".."}, {ID: "h6", Name: "h1"},
	}}
	for id, want := range map[string]string{
		"": "local", "h1": "edge-box", "h2": "h2", "h3": "h3", "h4": "h4", "h5": "h5", "h6": "h6", "gone": "gone",
	} {
		name := AddressName(dir, id)
		if name != want {
			t.Errorf("%q is called %q, want %q", id, name, want)
		}
		if back, ok := ByAddressName(dir, name); !ok || back != id {
			t.Errorf("%q reads back as %q, %v", name, back, ok)
		}
	}
	for _, name := range []string{"", "..", "a/b", "edge box"} {
		if id, ok := ByAddressName(dir, name); ok {
			t.Errorf("%q names a host: %q", name, id)
		}
	}
	if AddressName(nil, "") != "local" {
		t.Error("this machine has no name without paired hosts")
	}
}
