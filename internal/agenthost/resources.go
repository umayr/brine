package agenthost

import (
	"context"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
)

func (s *Service) ListResources(ctx context.Context, _ *agentapi.ListResourcesRequest) (*agentapi.ListResourcesResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	id, err := s.identify(ctx)
	if err != nil {
		return nil, err
	}
	observed := timestamppb.Now()
	inventory := s.Engine.ReadResourceInventory(ctx)
	s.markOwnNetworks(ctx, inventory.Networks)
	out := &agentapi.ListResourcesResponse{ObservedAt: observed, EngineId: id, AttachmentsComplete: inventory.AttachmentsComplete}
	if inventory.Networks != nil {
		out.Networks = &agentapi.Networks{}
		for _, n := range inventory.Networks {
			out.Networks.Items = append(out.Networks.Items, &agentapi.Network{
				Id: n.ID, Name: n.Name, Driver: n.Driver, Scope: n.Scope, Subnets: n.Subnets,
				Containers: n.Containers, UnusedCandidate: n.UnusedCandidate,
				MadeByBrine: n.MadeByBrine, Stacks: n.Stacks, Fixed: n.Fixed,
			})
		}
	}
	if inventory.Volumes != nil {
		out.Volumes = &agentapi.Volumes{StacksReported: inventory.StacksReported}
		for _, v := range inventory.Volumes {
			out.Volumes.Items = append(out.Volumes.Items, &agentapi.Volume{
				Name: v.Name, Driver: v.Driver, Scope: v.Scope, Containers: v.Containers, UnusedCandidate: v.UnusedCandidate, Stack: v.Stack, ComposeProject: v.ComposeProject, MoveId: v.MoveID,
			})
		}
	}
	return fit(out)
}
