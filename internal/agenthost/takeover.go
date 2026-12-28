package agenthost

import (
	"context"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// KeptContainers answers with the containers a take-over of the stack left
// stopped. It changes nothing.
func (s *Service) KeptContainers(ctx context.Context, in *agentapi.KeptContainersRequest) (*agentapi.KeptContainersResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	kept, err := d.Deployer.KeptContainers(ctx, in.GetStack())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.KeptContainersResponse{Answer: &agentapi.KeptContainersResponse_Refusal{Refusal: refusal}}, nil
	}
	list := &agentapi.KeptContainers{}
	for _, k := range kept {
		list.Items = append(list.Items, &agentapi.KeptContainer{Id: k.ID, Name: k.Name, Service: k.Service, KeptAs: k.KeptAs, Running: k.Running, Restart: k.Restart})
	}
	return &agentapi.KeptContainersResponse{Answer: &agentapi.KeptContainersResponse_Kept{Kept: list}}, nil
}

// RemoveKeptContainers removes kept containers and nothing else. The names of
// those removed come back also when not all were.
func (s *Service) RemoveKeptContainers(ctx context.Context, in *agentapi.RemoveKeptContainersRequest) (*agentapi.RemoveKeptContainersResponse, error) {
	if err := s.stopping(); err != nil {
		return nil, err
	}
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	removed, err := d.Deployer.RemoveKept(ctx, in.GetStack(), in.GetIds())
	out := &agentapi.RemoveKeptContainersResponse{Removed: removed}
	if err != nil {
		if out.Refusal, err = refusalOf(ctx, err); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func heldMessages(held []host.Held) []*agentapi.HeldContainer {
	var out []*agentapi.HeldContainer
	for _, h := range held {
		out = append(out, &agentapi.HeldContainer{Id: h.ID, Name: h.Name, Service: h.Service, Project: h.Project, Running: h.Running, Refused: h.Refused, Image: h.Image, Data: h.Data})
	}
	return out
}
