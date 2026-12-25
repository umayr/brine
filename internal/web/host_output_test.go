package web

import (
	"context"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

type outputStream struct {
	grpc.ClientStream
	data string
}

func (s *outputStream) Recv() (*agentapi.StreamContainerLogsResponse, error) {
	if s.data == "" {
		return nil, io.EOF
	}
	out := &agentapi.StreamContainerLogsResponse{Data: []byte(s.data)}
	s.data = ""
	return out, nil
}

type outputHost struct {
	*hosttest.DeployHost
	output string
	err    error
	reads  int
}

func (h *outputHost) StreamContainerLogs(context.Context, *agentapi.StreamContainerLogsRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.StreamContainerLogsResponse], error) {
	h.reads++
	return &outputStream{data: h.output}, h.err
}

type outputDir struct {
	*hosttest.DeployDir
	host *outputHost
}

func (d outputDir) Client(string) (agentapi.HostServiceClient, error) { return d.host, nil }

// An unready container's last lines are read when its request is opened by the
// owner, escaped, and never saved in the record.
func TestRecordShowsTheOutputOfWhatFailed(t *testing.T) {
	r := newDeployRig(t)
	host := &outputHost{DeployHost: r.host, output: "boot\n<script>alert(1)</script>\n"}
	r.svc.Dir = outputDir{r.dir, host}
	rec := &hostdeploy.Record{Version: 1, RequestID: strings.Repeat("a", 32), Stack: "web", Host: "h1", State: hostdeploy.StateRecorded, Outcome: "failed", Action: "up"}
	res, _ := protojson.Marshal(&agentapi.DeployResult{Outcome: "failed", Reason: "unhealthy", Resources: []*agentapi.ResourceResult{
		{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-app"}, Verb: "create", State: "failed", Reason: "unhealthy", ContainerId: strings.Repeat("b", 64)},
		{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-db"}, Verb: "create", State: "done", ContainerId: strings.Repeat("c", 64)},
	}})
	rec.Result = res
	testutil.OK(t, r.svc.Store.Save(rec))
	path := "/web/stacks/web/host/status?request=" + rec.RequestID
	w := r.do("GET", path, r.session, nil)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "Last output of container web-app") || !strings.Contains(body, "boot\n&lt;script&gt;") || host.reads != 1 {
		t.Fatalf("%d reads=%d %s", w.Code, host.reads, body)
	}
	saved, err := r.svc.Store.Load("web", rec.RequestID)
	if err != nil || strings.Contains(string(saved.Result), "boot") {
		t.Fatalf("saved: %v %s", err, saved.Result)
	}
	if w := r.do("GET", path, nil, nil); strings.Contains(w.Body.String(), "boot") || w.Code == 200 || host.reads != 1 {
		t.Fatalf("signed out: %d reads=%d", w.Code, host.reads)
	}
	host.err = io.ErrUnexpectedEOF
	if body := r.do("GET", path, r.session, nil).Body.String(); !strings.Contains(body, "The output of container web-app could not be read") {
		t.Fatalf("unreadable: %s", body)
	}
}
