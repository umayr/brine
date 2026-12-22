package server

import (
	"fmt"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

func TestAHostThatIsNotReadyAsksToBeTriedAgain(t *testing.T) {
	for _, err := range []error{hostdeploy.ErrNotReady, hosts.ErrChecking} {
		if got := apiRefusalReason(nil, fmt.Errorf("plan: %w", err)); got != "host_not_ready: try again" {
			t.Errorf("%v: reason %q", err, got)
		}
	}
}
