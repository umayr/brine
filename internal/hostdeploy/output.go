package hostdeploy

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

const (
	outputReadBytes = 1 << 20
	outputTimeout   = 5 * time.Second
)

// Output is a job or container that failed in a request, and the last lines it
// wrote. Unavailable means that they could not be read or that the host no
// longer has them, which is not the same as none.
type Output struct {
	Kind, Name, Detail string
	Lines              []string
	Unavailable        bool
}

// Of names the resource, such as "job seed".
func (o Output) Of() string { return o.Kind + " " + o.Name }

// Output reads from the host what the containers that failed in rec last wrote,
// which it kept from before it removed them. Logs can hold secrets that no one
// knows of: they are for someone who may read the stack's logs and is looking
// now, and are never put in a record, the audit log, an event or an alert.
func (s *Service) Output(ctx context.Context, rec *Record) []Output {
	var out []Output
	res := ResultOf(ShownRecord(ctx, rec))
	for _, step := range res.GetSteps() {
		if !EndedBadly(step) {
			continue
		}
		o := Output{Kind: step.GetResource().GetKind(), Name: step.GetResource().GetName(), Unavailable: true}
		for _, r := range res.GetResources() {
			if r.GetResource().GetKind() == o.Kind && r.GetResource().GetName() == o.Name {
				o.Detail = r.GetDetail()
			}
		}
		out = append(out, o)
	}
	if len(out) == 0 {
		return nil
	}
	client, err := s.Dir.Client(rec.Host)
	if err != nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, outputTimeout)
	defer cancel()
	said, err := client.FailedOutput(ctx, &agentapi.FailedOutputRequest{RequestId: rec.RequestID})
	if err != nil {
		return out
	}
	for _, w := range said.GetOutputs() {
		at := slices.IndexFunc(out, func(o Output) bool {
			return o.Kind == w.GetResource().GetKind() && o.Name == w.GetResource().GetName()
		})
		if at >= 0 {
			out[at].Lines, out[at].Unavailable = w.GetLines(), w.GetUnavailable()
		}
	}
	return out
}

// EndedBadly reports whether a step failed for what its container did. A
// command in a service that failed has only the cause that the job did.
func EndedBadly(step *agentapi.DeployStep) bool {
	if step.GetKind() == string(host.StepExec) {
		return step.GetState() == string(host.StepFailed)
	}
	return step.GetState() == string(host.StepFailed) &&
		slices.Contains([]host.Reason{host.ReasonExited, host.ReasonOutOfMemory, host.ReasonUnhealthy, host.ReasonTimeout}, host.Reason(step.GetCause())) &&
		slices.Contains([]host.StepKind{host.StepWaiting, host.StepHealth, host.StepJob, host.StepCheck}, host.StepKind(step.GetKind()))
}

// LastLines reads the last lines of a container's log on a host: at most lines
// of them and size bytes, without terminal codes.
func (s *Service) LastLines(ctx context.Context, on, id string, lines uint32, size int) ([]string, error) {
	client, err := s.Dir.Client(on)
	if err != nil {
		return nil, err
	}
	stream, err := client.StreamContainerLogs(ctx, &agentapi.StreamContainerLogsRequest{ContainerId: id, Tail: lines})
	if err != nil {
		return nil, err
	}
	var data []byte
	for {
		message, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return host.PlainLines(data, size), nil
		}
		if err != nil {
			return nil, err
		}
		// Stopping early would show lines that are not the last.
		if data = append(data, message.GetData()...); len(data) > outputReadBytes {
			return nil, errors.New("too much output")
		}
	}
}
