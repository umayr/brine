package remoteui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/store"
)

func refusalJSON(code string) string {
	return fmt.Sprintf(`{"refused":{"code":%q,"message":"fixed text","effects":"none"}}`, code)
}

func TestRefusalFromAndMessages(t *testing.T) {
	if _, ok := refusalFrom(agentclient.ErrDeploymentUnknown); ok {
		t.Fatal("unknown outcome treated as refusal")
	}
	code, ok := refusalFrom(fmt.Errorf("wrapped: %w", &agentclient.NotAdmittedError{Code: agentclient.RefusalStaleReview}))
	if !ok || code != agentclient.RefusalStaleReview || errors.Is(&agentclient.NotAdmittedError{}, agentclient.ErrDeploymentUnknown) {
		t.Fatal("typed refusal not detected")
	}
	for code, want := range map[string]string{
		agentclient.RefusalStaleReview:       "Review is out of date. Nothing was started. Review again.",
		agentclient.RefusalReviewUnavailable: "The agent could not reproduce the review. Nothing was started. Review again.",
		agentclient.RefusalNotEligible:       "This stack is not eligible for that operation on the target. Nothing was started. Review again.",
	} {
		if refusalMessage(code) != want {
			t.Fatalf("%s: %q", code, refusalMessage(code))
		}
	}
	if refusalMessage("OTHER") != "" {
		t.Fatal("unknown code has operator text")
	}
}

// A coded refusal closes the attempt as not admitted: a fresh review is allowed,
// the old request ID is never replayed, and the record is kept.
func TestManualStopCodedRefusalClosesIntentAndAllowsFreshReview(t *testing.T) {
	for code, want := range map[string]string{
		"STALE_REVIEW":       "Review is out of date. Nothing was started. Review again.",
		"REVIEW_UNAVAILABLE": "The agent could not reproduce the review. Nothing was started. Review again.",
		"NOT_ELIGIBLE":       "This stack is not eligible for that operation on the target. Nothing was started. Review again.",
	} {
		t.Run(code, func(t *testing.T) {
			f := newManualStopFixture(t)
			id := f.field(f.preview(), "id")
			f.refusal.Store(refusalJSON(code))
			f.refusalType.Store("application/json")
			w := f.submit(id)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, want) || !strings.Contains(body, `data-not-admitted="`+code+`"`) {
				t.Fatalf("refusal not shown: %d %s", w.Code, body)
			}
			if strings.Contains(body, "Stop not confirmed") || strings.Contains(body, "State succeeded") || strings.Contains(body, "Look up this exact request") {
				t.Fatal("refusal shown as unknown or success")
			}
			intent, err := f.fs.GetManualIntent(id)
			if err != nil || !intent.Resolved || intent.Refusal != code {
				t.Fatalf("intent not closed with refusal: %+v %v", intent, err)
			}
			if strings.Contains(body, "Refresh status") || strings.Contains(body, "deployment-request-id") {
				t.Fatal("refused result offers a status link for an ID Dill never recorded")
			}
			if w := f.submit(id); w.Code != 409 || f.sends.Load() != 1 {
				t.Fatal("refused request ID was reused")
			}
			f.refusal.Store("")
			p := f.preview()
			if p.Code != 200 {
				t.Fatalf("fresh review stayed blocked: %d", p.Code)
			}
			if f.field(p, "id") == id {
				t.Fatal("fresh review reused the request ID")
			}
		})
	}
}

// Anything short of the exact coded body stays unknown and keeps the stack blocked.
func TestManualStopAmbiguousConflictStaysUnknown(t *testing.T) {
	for name, tc := range map[string]struct{ ctype, body string }{
		"plain busy":     {"text/plain; charset=utf-8", "deployment busy\n"},
		"wrong type":     {"text/plain", refusalJSON("STALE_REVIEW")},
		"unknown code":   {"application/json", refusalJSON("SOMETHING_ELSE")},
		"extra key":      {"application/json", `{"refused":{"code":"STALE_REVIEW","message":"m","effects":"none","x":1}}`},
		"effects":        {"application/json", `{"refused":{"code":"STALE_REVIEW","message":"m","effects":"unknown"}}`},
		"malformed json": {"application/json", `{"refused":`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newManualStopFixture(t)
			id := f.field(f.preview(), "id")
			f.refusal.Store(tc.body)
			f.refusalType.Store(tc.ctype)
			w := f.submit(id)
			if !strings.Contains(w.Body.String(), "Stop not confirmed") || strings.Contains(w.Body.String(), "data-not-admitted") || strings.Contains(w.Body.String(), "Nothing was started") {
				t.Fatalf("ambiguous conflict not unknown: %s", w.Body.String())
			}
			if intent, _ := f.fs.GetManualIntent(id); intent.Resolved {
				t.Fatal("ambiguous conflict closed the intent")
			}
			f.refusal.Store("")
			if f.preview().Code != 409 {
				t.Fatal("unknown outcome unblocked a fresh review")
			}
		})
	}
}

// A Git-owned deployment that is refused is recorded like a fenced request:
// automation is disabled, the request is cleared and nothing retries.
func TestGitOutcomeRefusalBlocksAutomationWithoutRetry(t *testing.T) {
	s := &store.Stack{Name: "demo"}
	p := &store.RemoteGitPolicy{Enabled: true, Phase: "pending", Request: strings.Repeat("a", 32), Journal: strings.Repeat("b", 32), Reason: "awaiting-status"}
	next := gitOutcome(s, p, notAdmittedStatus(p.Request, "demo"))
	if next.Enabled || next.Phase != "blocked" || next.Reason != "not-admitted" || next.Request != "" || next.Journal != "" {
		t.Fatalf("refusal did not block automation: %+v", next)
	}
	// Without the original journal binding there is no proof; stay pending.
	p.Journal = ""
	if got := gitOutcome(s, p, notAdmittedStatus(p.Request, "demo")); got.Request == "" {
		t.Fatal("unbound refusal cleared the pending request")
	}
}
