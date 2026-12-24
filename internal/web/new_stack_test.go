package web

import (
	"strings"
	"testing"
)

// A new stack must deploy as it is: the README publishes Brine on 8080, and
// Podman resolves no short image name.
func TestNewStackDeploysAsItIs(t *testing.T) {
	source := defaultStackPkl("podman")
	for _, want := range []string{`image = "docker.io/library/nginx:alpine"`, "published = 8081"} {
		if !strings.Contains(source, want) {
			t.Errorf("starting stack lacks %s:\n%s", want, source)
		}
	}
}
