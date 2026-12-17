package api

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/localattempts"
)

func TestLocalAttemptStateFollowsReportedOutcomeAndEffects(t *testing.T) {
	id := "op_0123456789abcdef0123456789abcdef"
	boom := errors.New("not clean")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name  string
		ctx   context.Context
		err   error
		ev    *dill.OperationEvidence
		state localattempts.State
		want  *localattempts.Operation
	}{
		{"succeeded", context.Background(), nil, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "succeeded", Effects: "complete"}, localattempts.ReturnedOK, &localattempts.Operation{ID: id, Outcome: "succeeded", Effects: "complete"}},
		{"succeeded with no engine call", context.Background(), nil, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "succeeded", Effects: "none"}, localattempts.ReturnedOK, &localattempts.Operation{ID: id, Outcome: "succeeded", Effects: "none"}},
		{"failed before changes", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "failed", Effects: "none"}, localattempts.ReturnedError, &localattempts.Operation{ID: id, Outcome: "failed", Effects: "none"}},
		{"failed after partial changes", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "failed", Effects: "partial"}, localattempts.ReturnedError, &localattempts.Operation{ID: id, Outcome: "failed", Effects: "partial"}},
		{"unknown", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "unknown", Effects: "unknown"}, localattempts.Unknown, &localattempts.Operation{ID: id, Outcome: "unknown", Effects: "unknown"}},
		{"cancelled with unknown effects", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "cancelled", Effects: "unknown"}, localattempts.Unknown, &localattempts.Operation{ID: id, Outcome: "cancelled", Effects: "unknown"}},
		{"cancelled before changes", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "cancelled", Effects: "none"}, localattempts.ReturnedError, &localattempts.Operation{ID: id, Outcome: "cancelled", Effects: "none"}},
		{"success contradicted by the process", context.Background(), boom, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "succeeded", Effects: "complete"}, localattempts.Unknown, &localattempts.Operation{ID: id, Outcome: "succeeded", Effects: "complete"}},
		{"failure contradicted by exit 0", context.Background(), nil, &dill.OperationEvidence{Reported: true, OperationID: id, Outcome: "failed", Effects: "none", Contradicted: true}, localattempts.Unknown, &localattempts.Operation{ID: id, Outcome: "failed", Effects: "none"}},
		{"no valid result", context.Background(), boom, &dill.OperationEvidence{Outcome: "unknown", Effects: "unknown"}, localattempts.Unknown, &localattempts.Operation{Outcome: "unknown", Effects: "unknown"}},
		// No operation evidence: the previous rules.
		{"legacy ok", context.Background(), nil, nil, localattempts.ReturnedOK, nil},
		{"legacy error", context.Background(), boom, nil, localattempts.ReturnedError, nil},
		{"legacy interrupted", cancelled, nil, nil, localattempts.Unknown, nil},
		{"legacy unconfirmed process", context.Background(), dill.ErrProcessUnknown, nil, localattempts.Unknown, nil},
	} {
		state, op := localAttemptState(tc.ctx, tc.err, tc.ev)
		if state != tc.state || (op == nil) != (tc.want == nil) || (op != nil && *op != *tc.want) {
			t.Errorf("%s: %v %+v, want %v %+v", tc.name, state, op, tc.state, tc.want)
		}
	}
}
