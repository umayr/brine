package hostdeploy

import (
	"errors"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Brine cannot ask a host to start a job yet.
func TestBrineRefusesToStartAJob(t *testing.T) {
	t.Parallel()
	if _, err := normalAction(host.JobStart); !errors.Is(err, ErrActionUnavailable) || KnownAction(host.JobStart) {
		t.Fatal(err)
	}
}
