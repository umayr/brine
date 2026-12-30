package server

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
)

type jobHost struct {
	*syntheticHost
	refusal *agentapi.Refusal
}

func (h *jobHost) Plan(ctx context.Context, in *agentapi.PlanRequest, opts ...grpc.CallOption) (*agentapi.PlanResponse, error) {
	if h.refusal != nil {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: h.refusal}}, nil
	}
	return h.syntheticHost.Plan(ctx, in, opts...)
}

type jobDir struct {
	syntheticDir
	job *jobHost
}

func (d jobDir) Client(string) (agentapi.HostServiceClient, error) { return d.job, nil }

// The API's job start plans and applies on the host, and words the two refusals a
// caller can act on. It never sets a retry itself.
func TestAPIJobOfAHostStack(t *testing.T) {
	t.Parallel()
	s, _, host, _ := hostAutomationRig(t)
	job := &jobHost{syntheticHost: host}
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	s = remake(t, s, pairedWith(jobDir{syntheticDir{host}, job}, lab.Manager()))
	hs := hostStacks{s}
	r := httptest.NewRequest("POST", "/api/stacks/h1/example/job", nil)

	job.refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "unknown job"}
	if out := hs.RunJob(r, "example", "owner", "nothing", false); out.Refused != "unknown_job" || host.applies != 0 {
		t.Fatalf("unknown: %+v", out)
	}
	job.refusal = &agentapi.Refusal{Reason: "invalid_request", Detail: "job \"seed\" last outcome is unknown: run `dill job seed --retry`"}
	if out := hs.RunJob(r, "example", "owner", "seed", false); out.Refused != "job_retry_required" || host.applies != 0 {
		t.Fatalf("retry required: %+v", out)
	}
	job.refusal = nil
	out := hs.RunJob(r, "example", "owner", "seed", true)
	if out.Refused != "" || out.Outcome != "success" || host.applies != 1 || host.last.GetJobName() != "seed" || !host.last.GetRetryJob() {
		t.Fatalf("run: %+v %v", out, host.last)
	}
	if recs := records(t, s); len(recs) != 1 || !strings.HasPrefix(recs[0].Actor, "api: ") || recs[0].Action != hostdeploy.ActionJobStart {
		t.Fatalf("records: %+v", recs)
	}
}
