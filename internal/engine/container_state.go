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
	return strings.HasPrefix(status, "Up ") && (strings.Contains(status, "second") || strings.Contains(status, "About a minute"))
}

// SettleState marks a listed container that is between restarts.
func SettleState(c *ContainerInfo) {
	if c.State == "running" && c.RestartCount != nil && *c.RestartCount > 0 && startedRecently(c.Status) {
		c.State = "restarting"
	}
}
