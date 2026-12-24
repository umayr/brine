package hostdeploy

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"

	"github.com/umayr/brine/internal/agentapi"
)

var (
	// ErrDraftsUnsupported is a host whose agent cannot promise that planning a
	// draft uses no network, writes no secret file and changes nothing. Nothing
	// of the draft was sent to it.
	ErrDraftsUnsupported = errors.New("this host's agent cannot plan drafts; upgrade it to this Brine's release")
	// ErrStackOnHost refuses a draft of a new stack whose name containers on the
	// host already carry. What they run is not told.
	ErrStackOnHost = errors.New("containers of a stack with this name are already on the host; choose another name")
)

// DraftInput is a project nobody has accepted.
type DraftInput struct {
	Stack, Host, Entrypoint string
	Source                  Source
	Variables               map[string]string
	// New is a stack Brine does not have.
	New bool
}

// PlanDraft asks a host what an up of a draft would do. It takes no lock,
// records nothing, delivers no secret file and leaves nothing on the host, and
// its plan has no digest, so nothing can apply it.
func (s *Service) PlanDraft(ctx context.Context, in DraftInput) (*agentapi.DeployPlan, error) {
	type described struct {
		client agentapi.HostServiceClient
		desc   *agentapi.DescribeResponse
	}
	d, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (described, error) {
		c, desc, err := s.describe(ctx, in.Host, ActionUp)
		return described{c, desc}, err
	})
	if err != nil {
		return nil, err
	}
	if !d.desc.GetDeploy().GetPlanDrafts() {
		return nil, ErrDraftsUnsupported
	}
	answer, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*agentapi.PlanDraftResponse, error) {
		return sendDraft(ctx, d.client, in)
	})
	switch {
	case agentapi.ReasonOf(err) == agentapi.ReasonUnsupported:
		return nil, ErrDraftsUnsupported
	case agentapi.ReasonOf(err) == agentapi.ReasonBusy:
		return nil, ErrHostBusy
	case err != nil:
		return nil, err
	case answer.GetRefusal() != nil:
		return nil, &Refused{Refusal: answer.GetRefusal()}
	case answer.GetPlan() == nil:
		return nil, errors.New("the host's answer has no plan")
	}
	plan := answer.GetPlan()
	if in.New {
		for _, c := range plan.GetChanges() {
			if c.GetResource().GetKind() == "container" && c.GetVerb() != "create" {
				return nil, ErrStackOnHost
			}
		}
	}
	return plan, nil
}

func sendDraft(ctx context.Context, c agentapi.HostServiceClient, in DraftInput) (*agentapi.PlanDraftResponse, error) {
	archive, err := in.Source.Archive()
	if err != nil {
		return nil, &SourceError{err}
	}
	defer archive.Close()
	stream, err := c.PlanDraft(ctx)
	if err != nil {
		return nil, err
	}
	// A send that fails means the agent has answered; CloseAndRecv has why.
	send := func(m *agentapi.PlanDraftRequest) bool { return stream.Send(m) == nil }
	if !send(&agentapi.PlanDraftRequest{Part: &agentapi.PlanDraftRequest_Begin{Begin: &agentapi.PlanDraftBegin{Stack: in.Stack, Entrypoint: in.Entrypoint, Variables: in.Variables}}}) {
		return stream.CloseAndRecv()
	}
	h := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		n, rerr := archive.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if !send(&agentapi.PlanDraftRequest{Part: &agentapi.PlanDraftRequest_Chunk{Chunk: append([]byte(nil), buf[:n]...)}}) {
				return stream.CloseAndRecv()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, &SourceError{rerr}
		}
	}
	send(&agentapi.PlanDraftRequest{Part: &agentapi.PlanDraftRequest_End{End: &agentapi.UploadEnd{Sha256: h.Sum(nil)}}})
	return stream.CloseAndRecv()
}
