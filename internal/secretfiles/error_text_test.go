package secretfiles

import "testing"

func TestErrorTextWithAndWithoutAName(t *testing.T) {
	if got := (&Error{Reason: ReasonUnsupported}).Error(); got != "Secrets unavailable: target does not support managed secrets. No operation was started." {
		t.Errorf("no name: %q", got)
	}
	if got := (&Error{Name: "api-token", Reason: ReasonUnsupported}).Error(); got != "Secrets unavailable: api-token (target does not support managed secrets). No operation was started." {
		t.Errorf("named: %q", got)
	}
}
