package engine

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/docker/docker/api/types/container"
)

// The listings are as Docker 29 and Podman 5.4 answer for a mount of an image:
// what was mounted is in Name on one and in Source on the other.
func TestImageMounts(t *testing.T) {
	for name, listing := range map[string]string{
		"docker": `{"Mounts":[{"Type":"image","Name":"nginx:1","Source":"/var/lib/docker/rootfs/overlayfs/96a8"},{"Type":"bind","Source":"/srv"}]}`,
		"podman": `{"Mounts":[{"Type":"image","Source":"nginx:1"},{"Type":"bind","Source":"/srv"}]}`,
	} {
		var summary container.Summary
		if err := json.Unmarshal([]byte(listing), &summary); err != nil {
			t.Fatal(err)
		}
		if got := toContainerInfo(summary).ImageMounts; !slices.Equal(got, []string{"nginx:1"}) {
			t.Errorf("%s: mounted images = %q", name, got)
		}
	}
}
