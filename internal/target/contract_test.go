package target

import "testing"

func TestConfiguredIdentityReportsSelectionOnly(t *testing.T) {
	id := Configured("docker", "/synthetic/selected.sock")
	if id.Socket != "unix:///synthetic/selected.sock" || id.Status != "Configured only; target negotiation and readiness not established" {
		t.Fatalf("fabricated identity: %+v", id)
	}
}
