package deploys

import (
	"strings"
	"testing"
)

func TestImageString(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, content string
		one           bool
	}{
		{"assigned", "services {\n  [\"web\"] {\n    image = \"app:1\"\n  }\n}\n", true},
		{"local", "local app: String = \"app:1\"\n", true},
		{"one line", `services { ["web"] { image = "app:1" } }`, true},
		{"after an address on the line", `services { ["web"] { labels { ["u"] = "https://example.test" }; image = "app:1" } }`, true},
		{"named entries on one line", `services { ["web"] { image = "app:1" }; ["db"] { image = "db:1" } }`, true},
		{"commented out after an address", `u = "https://example.test" // image = "app:1"`, false},
		{"twice", "image = \"app:1\"\nimage = \"app:1\"\n", false},
		{"and in a comment", "// image = \"app:1\"\nimage = \"app:1\"\n", false},
		{"only in a comment", "// image = \"app:1\"\n", false},
		{"not assigned", `command { "app:1" }`, false},
		{"part of a longer one", `image = "registry.example.com/app:1"`, false},
		{"built", `image = "app:\(tag)"`, false},
	} {
		if _, one := FindImage(map[string]string{"a.pkl": c.content}, "app:1"); one != c.one {
			t.Errorf("%s: %v", c.name, one)
		}
	}
	for _, c := range [][4]string{
		{"app:1", "2", "", "app:2"},
		{"registry:5000/a/app:1.2-alpine", "1.3-alpine", "sha256:n", "registry:5000/a/app:1.3-alpine"},
		{"app:1@sha256:" + strings.Repeat("0", 64), "2", "sha256:n", "app:2@sha256:n"},
		{"app:1@sha256:" + strings.Repeat("0", 64), "2", "", ""},
	} {
		if got, _ := Retag(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%s: %q, want %q", c[0], got, c[3])
		}
	}
}
