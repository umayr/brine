package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hosttest"
)

// The host stands beside the name only where there is more than one.
func TestTheStackPageNamesItsTargetWhereThereAreSeveral(t *testing.T) {
	t.Parallel()
	for target, want := range map[string]bool{"paired": true, "local": false} {
		r, _ := updateRig(t, target, hosttest.Unchanged())
		page := r.do("GET", "/stacks/local/web", r.session, nil).Body.String()
		if got := strings.Contains(page, "data-stack-head-target"); got != want {
			t.Errorf("%s: target beside the name: %t, want %t", target, got, want)
		}
	}
}
