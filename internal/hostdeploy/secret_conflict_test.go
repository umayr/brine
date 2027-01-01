package hostdeploy

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/testutil"
)

// conflictHost refuses the requirements of a secret granted two ways.
type conflictHost struct{ *fakeHost }

func (conflictHost) SecretRequirements(context.Context, *agentapi.SecretRequirementsRequest, ...grpc.CallOption) (*agentapi.SecretRequirementsResponse, error) {
	refusal := &agentapi.Refusal{Reason: string(host.ReasonInvalidConfig), Secrets: []*agentapi.SecretState{
		{Grant: &agentapi.SecretGrant{Name: "db"}, Status: string(host.SecretConflictingGrants)}}}
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Refusal{Refusal: refusal}}, nil
}

// The Variables tab asks for the requirements, and a plan writes the bound
// secrets first: both name the secret and why.
func TestConflictingGrantsAreNamed(t *testing.T) {
	t.Parallel()
	f := lifecycleHost()
	s, in := setup(t, f)
	dataDir := t.TempDir()
	stacks := testutil.Stacks(t, dataDir)
	testutil.Create(t, stacks, "web", "value = 1\n")
	records := secretfiles.NewStore(dataDir, stacks)
	testutil.OK(t, records.Set("web", "db", 0, "owner", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}))
	s.Secrets = secretfiles.NewManager(records)
	s.Secrets.SetProviders(oneValue{})
	s.Dir = dir{conflictHost{f}}

	const why = `Secret "db" is granted with different uid, gid or mode. Give every grant the same uid, gid and mode`
	_, err := s.Requirements(context.Background(), in)
	if err == nil || err.Error() != "Secrets unavailable: "+why+". No operation was started." {
		t.Errorf("requirements: %v", err)
	}
	in.Action = ActionStart
	_, err = s.Plan(context.Background(), in)
	if err == nil || err.Error() != "Secrets unavailable: "+why+". No operation was started." || f.written != 0 {
		t.Errorf("plan: %v, written %d", err, f.written)
	}
}
