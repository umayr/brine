package remoteui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// TestEnrollmentBrowserFixture renders deterministic synthetic old/new data;
// browser tests using it do not exercise auth, transport or registry commits.
func TestEnrollmentBrowserFixture(t *testing.T) {
	path := os.Getenv("BRINE_ENROLLMENT_FIXTURE")
	if path == "" {
		t.Skip("browser fixture only")
	}
	prior := enrollmentRecord(t)
	candidate := prior
	candidate.Revision++
	candidate.Host = "updated.example"
	prior.DaemonID = "daemon x"
	candidate.DaemonID = "daemon  x"
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// The standalone document, as served when no shell is configured.
	rec := httptest.NewRecorder()
	writePage(rec, nil, nil, http.StatusOK, "Enroll remote host", enrollmentView, enrollmentPage{CSRF: "fixture-csrf", Token: "fixture-token", Previous: displayEnrollmentFields(prior), Candidate: displayEnrollmentFields(candidate)})
	if _, err = f.Write(rec.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
}
