package engine

import "testing"

func TestPodmanSocket(t *testing.T) {
	for uid, want := range map[int]string{0: "unix:///run/podman/podman.sock", 1000: "unix:///run/user/7/podman/podman.sock"} {
		if got := podmanSocket(uid, "/run/user/7"); got != want {
			t.Errorf("uid %d: %s", uid, got)
		}
	}
}
