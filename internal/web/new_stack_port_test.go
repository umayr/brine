package web

import (
	"strings"
	"testing"
)

// The README publishes Brine on 8080, so a starting stack on that port is
// refused at its first plan.
func TestNewStackStartsOffBrinesPort(t *testing.T) {
	source := defaultStackPkl("docker")
	if strings.Contains(source, "published = 8080") || !strings.Contains(source, "published = 8081") {
		t.Fatalf("starting stack publishes Brine's own port:\n%s", source)
	}
}
