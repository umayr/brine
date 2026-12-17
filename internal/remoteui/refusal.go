package remoteui

import (
	"errors"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/store"
)

// refusalFrom reports a coded Dill refusal: nothing was admitted or reserved
// for that request ID and nothing was started. Any other error is unknown.
func refusalFrom(err error) (code string, ok bool) {
	var na *agentclient.NotAdmittedError
	if errors.As(err, &na) {
		return na.Code, true
	}
	return "", false
}

// refusalMessage is the operator text for a known refusal code.
func refusalMessage(code string) string {
	switch code {
	case agentclient.RefusalStaleReview:
		return "Review is out of date. Nothing was started. Review again."
	case agentclient.RefusalReviewUnavailable:
		return "The agent could not reproduce the review. Nothing was started. Review again."
	case agentclient.RefusalNotEligible:
		return "This stack is not eligible for that operation on the target. Nothing was started. Review again."
	}
	return ""
}

// notAdmittedStatus is the verified-not-admitted result for a refused request.
func notAdmittedStatus(request, stack string) agentclient.DeploymentStatus {
	return agentclient.DeploymentStatus{RequestID: request, Stack: stack, State: "not-admitted", Effects: "none"}
}

// closeRefusedIntent records the refused attempt as settled so a fresh review
// is allowed. The record is kept; the old request ID is never reused.
func closeRefusedIntent(intents store.ManualDeploymentStore, intent store.ManualDeploymentIntent, code string) bool {
	intent.Refusal = code
	return intents.ResolveManualIntent(intent) == nil
}

// refusedWithoutEffects reports a failed status that only says Dill would not
// run the request, which says nothing about secret files.
func refusedWithoutEffects(status agentclient.DeploymentStatus) bool {
	if status.Effects != "none" || len(status.Errors) == 0 {
		return false
	}
	for _, e := range status.Errors {
		switch e.Code {
		case agentclient.RefusalStaleReview, agentclient.RefusalReviewUnavailable, agentclient.RefusalNotEligible, "BUSY":
		default:
			return false
		}
	}
	return true
}
