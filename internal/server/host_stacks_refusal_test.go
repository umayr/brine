package server

import (
	"fmt"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// The API answers a stack with secret history like a stop or a down of it: a
// conflict named secret_history, where the webhooks keep admission_denied, and a
// quarantined stack is admission_denied for both.
func TestAPIRefusalNamesSecretHistory(t *testing.T) {
	legacy := fmt.Errorf("teardown: %w", hostdeploy.ErrLegacySecret)
	if got := apiRefusalReason(nil, legacy); got != "secret_history" {
		t.Errorf("api: %s", got)
	}
	if got := hostRefusalReason(nil, legacy); got != "admission_denied" {
		t.Errorf("webhooks: %s", got)
	}
	if got := apiRefusalReason(nil, hostdeploy.ErrQuarantined); got != "admission_denied" {
		t.Errorf("quarantined: %s", got)
	}
}

func TestBusyHostRefusalNamesTheRetry(t *testing.T) {
	if got := apiRefusalReason(nil, hostdeploy.ErrHostBusy); got != "host_busy: the host is busy with other uploads; try again" {
		t.Errorf("api: %s", got)
	}
	if got := hostRefusalReason(nil, hostdeploy.ErrHostBusy); got != "host_busy" {
		t.Errorf("webhooks: %s", got)
	}
}
