package main

import "testing"

func TestPodmanSocketOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		uid              int
		runtimeDir, want string
	}{
		{0, "", "unix:///run/podman/podman.sock"},
		{0, "/run/user/1000", "unix:///run/podman/podman.sock"},
		{1000, "/run/user/1000", "unix:///run/user/1000/podman/podman.sock"},
		{1000, "", "unix:///run/user/1000/podman/podman.sock"},
	} {
		if got := podmanSocketOf(tc.uid, tc.runtimeDir); got != tc.want {
			t.Errorf("uid %d, %q: %s", tc.uid, tc.runtimeDir, got)
		}
	}
}
