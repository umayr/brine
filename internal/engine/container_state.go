package engine

import (
	"strings"
	"time"
)

// A crash-looping container is reported as running for the moments between two
// restarts, so the engine's word changes from one read to the next. Everything
// Brine shows reads State from here: a container the engine restarted and that
// has not stayed up for steadyAfter is restarting, not running. Status keeps the
// engine's own text.
const steadyAfter = 2 * time.Minute

// startedRecently reads a list's Status, "Up 4 seconds" or "Up About a
// minute". go-units words anything from two minutes up otherwise.
func startedRecently(status string) bool {
	return strings.HasPrefix(status, "Up ") && recent(status)
}

func recent(status string) bool {
	return strings.Contains(status, "second") || strings.Contains(status, "About a minute")
}

// settleState marks a listed container that is between restarts, and says
// exited for Podman's stopped: the process has ended and the engine has not
// cleaned up yet, which is how a crash loop looks on it most of the time.
func settleState(c *ContainerInfo) {
	again := c.RestartCount != nil && *c.RestartCount > 0
	switch {
	case c.State == "running" && again && startedRecently(c.Status),
		// "Exited (1) 3 seconds ago"
		c.State == "stopped" && again && recent(c.Status):
		c.State = "restarting"
	case c.State == "stopped":
		c.State = "exited"
	}
}

// Unsettled says that a listed container started or ended so recently, or is
// between restarts, that an inspect may give it another state than the list.
func Unsettled(c ContainerInfo) bool {
	return c.State == "restarting" || recent(c.Status)
}
