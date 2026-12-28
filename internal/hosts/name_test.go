package hosts

import (
	"strings"
	"testing"
)

func TestHostNamesFitAnAddress(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 80)
	for in, want := range map[string]string{
		"nas":             "nas",
		"nas.example.com": "nas.example.com",
		"Media server":    "Media-server",
		"a/b?c#d":         "a-b-c-d",
		"..":              "",
		"- pi (2)":        "pi-2",
		"büro":            "b-ro",
		long:              long[:64],
	} {
		got := FitName(in)
		if got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
		if got != "" && !ValidName(got) {
			t.Errorf("%q became %q, which no host can have", in, got)
		}
	}
	for _, name := range []string{"", ".", "..", "-a", "a b", "a/b", long} {
		if ValidName(name) {
			t.Errorf("%q is taken for a name", name)
		}
	}
}
