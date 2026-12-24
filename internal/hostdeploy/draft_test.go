package hostdeploy

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
)

type draftStream struct {
	grpc.ClientStream
	host *draftHost
	sent []*agentapi.PlanDraftRequest
}

func (s *draftStream) Send(m *agentapi.PlanDraftRequest) error {
	s.host.sent = append(s.host.sent, m)
	return nil
}

func (s *draftStream) CloseAndRecv() (*agentapi.PlanDraftResponse, error) {
	return s.host.answer, s.host.err
}

// draftHost is a host that plans drafts.
type draftHost struct {
	*fakeHost
	answer *agentapi.PlanDraftResponse
	err    error
	sent   []*agentapi.PlanDraftRequest
}

func (h *draftHost) PlanDraft(context.Context, ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.PlanDraftRequest, agentapi.PlanDraftResponse], error) {
	return &draftStream{host: h}, nil
}

func draftPlan(verb string) *agentapi.PlanDraftResponse {
	return &agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: &agentapi.DeployPlan{
		UncheckedSecrets: []string{"db"},
		Changes:          []*agentapi.PlannedChange{{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web"}}},
	}}}
}

func TestPlanDraft(t *testing.T) {
	h := &draftHost{fakeHost: newFake(), answer: draftPlan("recreate")}
	s, in := setup(t, h.fakeHost)
	s.Dir = dir{h}
	draft := DraftInput{Stack: in.Stack, Host: in.Host, Entrypoint: in.Entrypoint, Variables: in.Variables, Source: in.Source}

	// An agent that does not say it can is sent nothing of the draft.
	if _, err := s.PlanDraft(t.Context(), draft); !errors.Is(err, ErrDraftsUnsupported) || len(h.sent) != 0 {
		t.Fatal(err, h.sent)
	}
	h.deploy.PlanDrafts = true
	plan, err := s.PlanDraft(t.Context(), draft)
	if err != nil || !slices.Equal(plan.GetUncheckedSecrets(), []string{"db"}) {
		t.Fatal(plan, err)
	}
	if len(h.sent) != 3 || h.sent[0].GetBegin().GetVariables()["BRINE_VAR_A"] != "1" || string(h.sent[1].GetChunk()) != "tar bytes" || len(h.sent[2].GetEnd().GetSha256()) != 32 {
		t.Fatal(h.sent)
	}
	// Nothing else was asked of the host, and nothing is recorded.
	if h.written != 0 || len(h.planReqs) != 0 || h.applies != 0 {
		t.Fatal("the draft went down the normal path")
	}
	if records, err := s.Store.List(in.Stack); err != nil || len(records) != 0 {
		t.Fatal(records, err)
	}

	draft.New = true
	for _, verb := range []string{"recreate", "keep", "none", "start"} {
		h.answer = draftPlan(verb)
		if plan, err := s.PlanDraft(t.Context(), draft); !errors.Is(err, ErrStackOnHost) || plan != nil {
			t.Error(verb, plan, err)
		}
	}
	h.answer = draftPlan("create")
	if _, err := s.PlanDraft(t.Context(), draft); err != nil {
		t.Fatal(err)
	}

	h.answer = &agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "evaluation_failed"}}}
	var refused *Refused
	if _, err := s.PlanDraft(t.Context(), draft); !errors.As(err, &refused) {
		t.Fatal(err)
	}
	h.answer = &agentapi.PlanDraftResponse{}
	if _, err := s.PlanDraft(t.Context(), draft); err == nil {
		t.Fatal("an answer with no plan passed")
	}
	for reason, want := range map[agentapi.Reason]error{agentapi.ReasonUnsupported: ErrDraftsUnsupported, agentapi.ReasonBusy: ErrHostBusy} {
		h.err = agentapi.NewError(reason, "x")
		if _, err := s.PlanDraft(t.Context(), draft); !errors.Is(err, want) {
			t.Error(reason, err)
		}
	}
	draft.Source.Archive = func() (io.ReadCloser, error) { return nil, errors.New("gone") }
	var source *SourceError
	if _, err := s.PlanDraft(t.Context(), draft); !errors.As(err, &source) {
		t.Fatal(err)
	}
}
