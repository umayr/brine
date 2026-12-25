package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosttest"
)

// logHost answers log reads with fixed output.
type logHost struct {
	*jobHost
	output string
	asked  []*agentapi.StreamContainerLogsRequest
}

func (h *logHost) StreamContainerLogs(_ context.Context, in *agentapi.StreamContainerLogsRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.StreamContainerLogsResponse], error) {
	h.asked = append(h.asked, in)
	return &logStream{data: []byte(h.output)}, nil
}

type logStream struct {
	grpc.ClientStream
	data []byte
}

func (s *logStream) Recv() (*agentapi.StreamContainerLogsResponse, error) {
	if s.data == nil {
		return nil, io.EOF
	}
	out := &agentapi.StreamContainerLogsResponse{Data: s.data}
	s.data = nil
	return out, nil
}

type logDir struct {
	syntheticDir
	host *logHost
}

func (d logDir) Client(string) (agentapi.HostServiceClient, error) { return d.host, nil }

// A failed job's answer ends with the last lines it wrote, which Brine reads
// from the host for that answer and keeps nowhere.
func TestAPIFailedJobCarriesItsOutput(t *testing.T) {
	s, _, host, _ := hostAutomationRig(t)
	host.actions = []string{"up", "job"}
	logs := &logHost{jobHost: &jobHost{syntheticHost: host}, output: "starting\r\n\x1b[31mno such table\x1b[0m\n[brine:done] job complete\n"}
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	s = remake(t, s, pairedWith(logDir{syntheticDir{host}, logs}, lab.Manager()))
	id := strings.Repeat("a", 64)
	host.outcome, host.reason = "failed", "job_failed"
	host.resources = []*agentapi.ResourceResult{{
		Verb: "run", State: "failed", Reason: "job_failed", Detail: "job seed exited with 3", ContainerId: id,
		Resource: &agentapi.DeployResource{Kind: "job", Name: "seed"},
	}}
	r := httptest.NewRequest("POST", "/api/stacks/example/job", nil)
	out := hostStacks{s}.RunJob(r, "example", "owner", "seed", false)
	want := []string{
		"job seed failed: job seed exited with 3",
		"job seed | starting",
		"job seed | no such table",
		"job seed | [brine:done] job complete",
	}
	if out.Outcome != "failure" || strings.Join(out.Output, "\n") != strings.Join(want, "\n") {
		t.Fatalf("answer: %+v", out)
	}
	if len(logs.asked) != 1 || logs.asked[0].GetContainerId() != id || logs.asked[0].GetFollow() || logs.asked[0].GetTail() == 0 || logs.asked[0].GetTail() > 50 {
		t.Fatalf("asked: %+v", logs.asked)
	}
	kept, err := json.Marshal(records(t, s))
	if err != nil || strings.Contains(string(kept), "no such table") {
		t.Fatalf("output was stored: %s %v", kept, err)
	}

	// A host that names no container, as an older one does for a job, gives none.
	host.resources[0].ContainerId = ""
	logs.asked = nil
	out = hostStacks{s}.RunJob(r, "example", "owner", "seed", true)
	if len(logs.asked) != 0 || strings.Join(out.Output, "\n") != "job seed failed: job seed exited with 3" {
		t.Fatalf("without a container: %+v %v", out, logs.asked)
	}
}
