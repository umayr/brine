package remoteui

import (
	"context"
	"errors"
	"github.com/umayr/brine/internal/agentclient"
	"reflect"
	"testing"
)

type executionFixture struct {
	starts, finishes int
	deny             bool
	got              agentclient.DeploymentStatus
	sent             bool
}

func (o *executionFixture) Started() error {
	o.starts++
	if o.deny {
		return errors.New("journal unavailable")
	}
	return nil
}
func (o *executionFixture) Finished(s agentclient.DeploymentStatus, _ error, sent bool) {
	o.finishes++
	o.got = s
	o.sent = sent
}
func TestRemoteExecutionObservationDoesNotGrantReplayOrRewriteResults(t *testing.T) {
	h := &Deployment{}
	o := &executionFixture{}
	factories, calls := 0, 0
	h.SetExecutionObserver(func(context.Context, ExecutionMetadata) (ExecutionObservation, error) { factories++; return o, nil })
	status := agentclient.DeploymentStatus{RequestID: "synthetic", State: "failed", Effects: "partial"}
	rpcErr := errors.New("transport")
	run := func() (agentclient.DeploymentStatus, error) { calls++; return status, rpcErr }
	got, e := h.observeTarget(context.Background(), ExecutionMetadata{}, run)
	if !reflect.DeepEqual(got, status) || e != rpcErr || calls != 1 || o.starts != 1 || o.finishes != 1 || !o.sent {
		t.Fatal("observer changed actual return or replayed")
	}
	o.deny = true
	h.observeTarget(context.Background(), ExecutionMetadata{}, run)
	if calls != 1 || o.sent {
		t.Fatal("journal denial executed target")
	}
	h.observeTarget(WithObservedExecution(context.Background()), ExecutionMetadata{}, run)
	if calls != 2 || factories != 2 {
		t.Fatal("incoming observation duplicated")
	}
}

func TestObserverRecordsCodedRefusalAsNotAdmitted(t *testing.T) {
	h := &Deployment{}
	o := &executionFixture{}
	h.SetExecutionObserver(func(context.Context, ExecutionMetadata) (ExecutionObservation, error) { return o, nil })
	refusal := &agentclient.NotAdmittedError{Code: agentclient.RefusalStaleReview}
	_, e := h.observeTarget(context.Background(), ExecutionMetadata{Request: "req", Stack: "demo"}, func() (agentclient.DeploymentStatus, error) {
		return agentclient.DeploymentStatus{}, refusal
	})
	if e != refusal || !o.sent || o.got.State != "not-admitted" || o.got.Effects != "none" || o.got.RequestID != "req" || o.got.Stack != "demo" {
		t.Fatal("refusal not recorded as not admitted", o.got, e)
	}
	// An ambiguous failure is still unknown: no status is recorded.
	o.got = agentclient.DeploymentStatus{}
	h.observeTarget(context.Background(), ExecutionMetadata{Request: "req", Stack: "demo"}, func() (agentclient.DeploymentStatus, error) {
		return agentclient.DeploymentStatus{}, agentclient.ErrDeploymentUnknown
	})
	if o.got.State != "" {
		t.Fatal("ambiguous failure recorded a status")
	}
}
