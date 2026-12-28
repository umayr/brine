package hosts

import (
	"context"
	"strings"
	"testing"
)

// named is each host's name by its ID, as web.Handler says them.
type named map[string]string

func (n named) HostName(id string) string {
	if name, ok := n[id]; ok {
		return name
	}
	return "its removed host"
}

func (n named) HostNamed(_ context.Context, name string) (string, bool) {
	if strings.EqualFold(name, LocalName) {
		return LocalName, true
	}
	for id, taken := range n {
		if strings.EqualFold(name, taken) {
			return id, true
		}
	}
	return "", false
}

// An address says a host's name, "local" always reads as this machine, and a host
// that has no name any more goes by its ID.
func TestAHostsNameInAnAddress(t *testing.T) {
	names := named{LocalName: "studio", "h1": "edge", "h2": "nas"}
	for id, want := range map[string]string{"": "studio", "h1": "edge", "h2": "nas", "gone": "gone"} {
		name := AddressName(names, id)
		if name != want {
			t.Errorf("%q is called %q, want %q", id, name, want)
		}
		if back, ok := ByAddressName(names, name); !ok || back != id {
			t.Errorf("%q reads back as %q, %v", name, back, ok)
		}
	}
	for name, want := range map[string]string{"local": "", "LOCAL": "", "Edge": "h1", "h1": "h1"} {
		if id, ok := ByAddressName(names, name); !ok || id != want {
			t.Errorf("%q reads as %q, %v, want %q", name, id, ok, want)
		}
	}
	for _, name := range []string{"", "..", "a/b", "edge box"} {
		if id, ok := ByAddressName(names, name); ok {
			t.Errorf("%q names a host: %q", name, id)
		}
	}
	if AddressName(nil, "") != "local" || AddressName(named{LocalName: "local"}, "") != "local" {
		t.Error("this machine is local until it has a name")
	}
}
