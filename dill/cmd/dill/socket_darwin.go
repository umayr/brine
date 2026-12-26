package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// podmanSocket returns the Podman socket URI for macOS, as the default Podman
// machine says. It is empty without Podman or without a machine; after any other
// failure Podman may be there.
func podmanSocket(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "podman", "machine", "inspect",
		"--format", "{{.ConnectionInfo.PodmanSocket.Path}}").Output()
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.As(err, &exit) && bytes.Contains(exit.Stderr, []byte("VM does not exist")):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("podman machine inspect: %w", err)
	}
	path := strings.TrimSpace(string(out))
	if path == "" {
		return "", nil
	}
	return "unix://" + path, nil
}
