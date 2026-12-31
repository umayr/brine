package web

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

func TestJobRefusalWords(t *testing.T) {
	t.Parallel()
	refused := func(reason host.Reason) error {
		return &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: string(reason), Detail: "password=hunter2"}}
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: %w", deploys.ErrJobRunning, refused(host.ReasonJobRunning)), "A job of this stack runs or waits to. Try again once its run has ended."},
		{deploys.ErrNoRun, "That run has already ended."},
		{refused(host.ReasonImageUnavailable), "The host refused: image unavailable."},
		{hostdeploy.ErrNotDeployable, "This host cannot deploy right now."},
		{errors.New("the variables cannot be read"), "The variables cannot be read."},
	} {
		if got := string(jobRefusal(c.err)); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

// Run job is offered where the host refused for a job that has not succeeded,
// to who may run one.
func TestRunJobOfARefusal(t *testing.T) {
	t.Parallel()
	h := newDeployRig(t).handler
	rec := &hostdeploy.Record{RequestID: strings.Repeat("a", 32), Stack: "web", Action: "up", Outcome: hostdeploy.OutcomeDeclined, State: hostdeploy.StateRecorded}
	for _, c := range []struct {
		reason host.Reason
		may    may
		want   bool
	}{{host.ReasonJobRequired, may{}, true}, {host.ReasonJobRequired, may{belowDeployer: true, belowOwner: true}, false}, {host.ReasonEngineError, may{}, false}} {
		rec.Reason = c.reason
		view := h.deploys.recordView(rec, nil)
		view.limit(c.may)
		w := httptest.NewRecorder()
		h.render(w, "host-record", view)
		if got := strings.Contains(w.Body.String(), "data-host-run-job"); got != c.want {
			t.Errorf("%s %+v: Run job %v: %s", c.reason, c.may, got, w.Body)
		}
	}
	// The job the refusal names is on the button, for the form to choose.
	rec.Reason, rec.Result = host.ReasonJobRequired, []byte(`{"job":"seed"}`)
	for name, data := range map[string]any{"host-record": h.deploys.recordView(rec, nil),
		"host-notice": h.hostMessage(context.Background(), &hostdeploy.Refused{Refusal: &agentapi.Refusal{Reason: "job_required", Job: "seed"}})} {
		w := httptest.NewRecorder()
		h.render(w, name, data)
		if !strings.Contains(w.Body.String(), `data-job="seed"`) {
			t.Errorf("%s does not name the job: %s", name, w.Body)
		}
	}
	for code, want := range map[string]bool{"job_required": true, "engine_error": false} {
		w := httptest.NewRecorder()
		h.render(w, "host-notice", hostNoticeData{Tone: "warn", Title: "Not done", Code: code})
		if got := strings.Contains(w.Body.String(), "data-host-run-job"); got != want {
			t.Errorf("notice %s: Run job %v", code, got)
		}
	}
}
