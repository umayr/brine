package remoteui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentclient"
)

// TestDeploymentStatusBrowserFixture renders the real status template with
// synthetic results; the handler tests exercise lookup and admission.
func TestDeploymentStatusBrowserFixture(t *testing.T) {
	dir := os.Getenv("BRINE_DEPLOYMENT_STATUS_FIXTURE")
	if dir == "" {
		t.Skip("browser fixture only")
	}
	const id = "1a23456789abcdef0123456789abcdef"
	unverified := deploymentPage{Host: "demo", ID: id}
	unverified.showGenericStatus(agentclient.DeploymentStatus{RequestID: id, Stack: "unverified-stack", State: "not-admitted", Effects: "none"})
	for name, page := range map[string]deploymentPage{
		"recover":  {Host: "demo", ID: id, CSRF: "synthetic-csrf", ManualRecover: true, Error: deploymentStatusUnavailable},
		"prepared": {Host: "demo", Stack: "synthetic", ID: id, CSRF: "synthetic-csrf", PreparedRecover: true, Error: deploymentStatusUnavailable},
		"candidate": {Host: "demo", Stack: "synthetic", ID: id, CSRF: "synthetic-csrf", Prepared: &agentclient.PreparedReview{
			CandidateDigest: "sha256:" + strings.Repeat("c", 64), ExpiresAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
			Actions: []agentclient.PreparedReviewAction{{Service: "web", Action: "recreate", Image: "docker.io/library/alpine@sha256:" + strings.Repeat("f", 64)}},
		}},
		"refused-stale":       {Host: "demo", Stack: "synthetic", ID: id, Refused: agentclient.RefusalStaleReview, Error: refusalMessage(agentclient.RefusalStaleReview)},
		"refused-unavailable": {Host: "demo", Stack: "synthetic", ID: id, Refused: agentclient.RefusalReviewUnavailable, Error: refusalMessage(agentclient.RefusalReviewUnavailable)},
		"refused-ineligible":  {Host: "demo", Stack: "synthetic", ID: id, Refused: agentclient.RefusalNotEligible, Error: refusalMessage(agentclient.RefusalNotEligible)},
		"unverified":          unverified,
		"unavailable":         {Host: "demo", ID: id, Error: deploymentStatusUnavailable},
		"partial": {Host: "demo", ID: id, Status: &agentclient.DeploymentStatus{
			RequestID: id, Stack: "synthetic", State: "failed", Effects: "partial", OperationID: "op_" + id,
		}},
		"unknown": {Host: "demo", ID: id, Status: &agentclient.DeploymentStatus{
			RequestID: id, Stack: "synthetic", State: "unknown", Effects: "unknown",
		}},
	} {
		f, err := os.Create(filepath.Join(dir, name+".html"))
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		writePage(rec, nil, nil, http.StatusOK, "Remote deployment", deploymentView, page)
		_, renderErr := f.Write(rec.Body.Bytes())
		closeErr := f.Close()
		if renderErr != nil || closeErr != nil {
			t.Fatalf("write fixture: render %v, close %v", renderErr, closeErr)
		}
	}
}
