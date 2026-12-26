package deploys

import (
	"errors"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
)

// A secret file has the status its host reports, and unknown when the host
// cannot be asked.
func TestSecretStatusComesFromTheHost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	st := r.stack(t)
	st.Host = "h1"
	r.host.Secrets = &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: &agentapi.SecretStates{Items: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "api-token"}, Status: "present", Managed: true},
	}}}}
	declared := []secretfiles.Status{{Requirement: secretfiles.Requirement{Name: "api-token", Mode: "0400"}, Status: "missing"}, {Requirement: secretfiles.Requirement{Name: "other", Mode: "0400"}}}
	r.SecretStatus(t.Context(), st, declared)
	if declared[0].Status != "present" || declared[1].Status != "" {
		t.Fatalf("statuses: %+v", declared)
	}

	// A refusal (for example a read-only host) leaves every status unknown.
	r.host.Secrets = &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "permission_denied"}}}
	declared = []secretfiles.Status{{Requirement: secretfiles.Requirement{Name: "api-token", Mode: "0400"}}}
	r.SecretStatus(t.Context(), st, declared)
	if declared[0].Status != "" {
		t.Fatalf("status after a refusal: %+v", declared)
	}
	if _, err := r.Requests.SecretStatus(t.Context(), "nowhere", "web", nil); !errors.Is(err, hosts.ErrNotFound) {
		t.Fatalf("unknown host: %v", err)
	}
}
