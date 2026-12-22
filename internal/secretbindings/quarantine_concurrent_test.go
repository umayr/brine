package secretbindings

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// Requests at the same time read the record one after another, and none is
// refused because another is reading it.
func TestSimultaneousChecksAreNotRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	q, err := NewQuarantine(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if err := q.Check("stack"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestAdmissionRefusalGivesTheReason(t *testing.T) {
	for want, err := range map[string]error{
		"another process":   unix.EWOULDBLOCK,
		"record names":      ErrDeploymentQuarantined,
		"could not be read": errors.New("invalid quarantine ledger"),
	} {
		if got := AdmissionRefusal(err); !strings.Contains(got, want) || !strings.Contains(got, "no operation started") {
			t.Errorf("%v: %s", err, got)
		}
	}
}
