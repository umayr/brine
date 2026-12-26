package main

import (
	"context"
	"fmt"
	"os"
)

// podmanSocket returns the Podman socket URI for Linux.
func podmanSocket(_ context.Context) (string, error) {
	return podmanSocketOf(os.Geteuid(), os.Getenv("XDG_RUNTIME_DIR")), nil
}

// podmanSocketOf is the system's socket for root, whose XDG_RUNTIME_DIR sudo may
// have kept from another user, and else the one in the user's runtime folder.
func podmanSocketOf(uid int, runtimeDir string) string {
	switch {
	case uid == 0:
		return "unix:///run/podman/podman.sock"
	case runtimeDir != "":
		return "unix://" + runtimeDir + "/podman/podman.sock"
	}
	return fmt.Sprintf("unix:///run/user/%d/podman/podman.sock", uid)
}
