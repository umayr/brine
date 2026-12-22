package agenthost

import (
	"context"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
)

// ListDataSnapshots answers with Dill's records of what was saved of a stack's
// data. It changes nothing.
func (s *Service) ListDataSnapshots(ctx context.Context, in *agentapi.ListDataSnapshotsRequest) (*agentapi.ListDataSnapshotsResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, deployReadTimeout)
	defer cancel()
	records, err := d.Deployer.Snapshots(ctx, in.GetStack())
	if err != nil {
		refusal, callErr := refusalOf(ctx, err)
		if callErr != nil {
			return nil, callErr
		}
		return &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Refusal{Refusal: refusal}}, nil
	}
	list := &agentapi.DataSnapshots{}
	for _, r := range records {
		// Its place is Dill's own fingerprint and never leaves the host.
		m := &agentapi.DataSnapshot{Id: r.ID, Service: r.Service, State: string(r.State), RequestId: r.RequestID, ImageId: r.ImageID, Host: r.Host, Kind: string(r.Kind),
			RemoveRequestId: r.RemoveRequestID}
		if !r.Created.IsZero() {
			m.Created = timestamppb.New(r.Created)
		}
		list.Items = append(list.Items, m)
	}
	out := &agentapi.ListDataSnapshotsResponse{Answer: &agentapi.ListDataSnapshotsResponse_Snapshots{Snapshots: list}}
	return fit(out)
}
