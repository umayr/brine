package agenthost

import (
	"context"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

func (s *Service) SecretRequirements(ctx context.Context, in *agentapi.SecretRequirementsRequest) (*agentapi.SecretRequirementsResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	if in.GetRecipe() == nil {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a recipe is required")
	}
	recipe, err := d.recipe(in.GetStack(), in.GetRecipe())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	grants, err := d.Deployer.SecretRequirements(ctx, in.GetStack(), recipe)
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Refusal{Refusal: refusal}}, nil
	}
	out := &agentapi.SecretGrants{}
	for _, g := range grants {
		out.Items = append(out.Items, grantMessage(g))
	}
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: out}}, nil
}

func (s *Service) SecretStatus(ctx context.Context, in *agentapi.SecretStatusRequest) (*agentapi.SecretStatusResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	grants := make([]host.SecretGrant, 0, len(in.GetGrants()))
	for _, g := range in.GetGrants() {
		grants = append(grants, hostGrant(g))
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	states, err := d.Deployer.SecretStatus(ctx, in.GetStack(), grants)
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_Refusal{Refusal: refusal}}, nil
	}
	out := &agentapi.SecretStates{}
	for _, state := range states {
		out.Items = append(out.Items, secretStateMessage(state))
	}
	return &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: out}}, nil
}

func (s *Service) WriteSecret(ctx context.Context, in *agentapi.WriteSecretRequest) (*agentapi.WriteSecretResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	if err := d.Deployer.WriteSecret(ctx, in.GetStack(), hostGrant(in.GetGrant()), in.GetValue()); err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.WriteSecretResponse{Refusal: refusal}, nil
	}
	return &agentapi.WriteSecretResponse{}, nil
}

func (s *Service) RemoveSecret(ctx context.Context, in *agentapi.RemoveSecretRequest) (*agentapi.RemoveSecretResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	removed, err := d.Deployer.RemoveSecret(ctx, in.GetStack(), in.GetName())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.RemoveSecretResponse{Refusal: refusal}, nil
	}
	return &agentapi.RemoveSecretResponse{Removed: removed}, nil
}
