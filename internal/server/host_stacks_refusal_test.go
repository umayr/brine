package server

import (
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

func TestBusyHostRefusalNamesTheRetry(t *testing.T) {
	if got := apiRefusalReason(nil, hostdeploy.ErrHostBusy); got != "host_busy: the host is busy with other uploads; try again" {
		t.Errorf("api: %s", got)
	}
	if got := hostRefusalReason(nil, hostdeploy.ErrHostBusy); got != "host_busy" {
		t.Errorf("webhooks: %s", got)
	}
}
