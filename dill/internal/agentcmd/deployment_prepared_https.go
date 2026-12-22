package agentcmd

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

const (
	preparedCandidatesPath = "/v1/deploy/candidates"
	preparedApplyPath      = "/v1/deploy/candidate-apply"
)

func preparedPath(path string) bool {
	return path == preparedCandidatesPath || path == preparedApplyPath
}

func preparedHTTPSAvailable(handler http.Handler, path string) bool {
	h, ok := handler.(*applyEndpoint)
	if !ok || h == nil || h.prepared == nil || h.prepared.store == nil || h.prepared.current == nil || h.history == nil || h.stages == nil || h.slot == nil {
		return false
	}
	return path == preparedCandidatesPath && h.prepared.capture != nil || path == preparedApplyPath && h.prepared.execute != nil
}

// servePrepared runs after HTTPS credential, exact route grant and journal
// checks. Neither branch can fall through to ordinary deploy or preview.
func (h *applyEndpoint) servePrepared(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !preparedHTTPSAvailable(h, r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	if !h.history.available() {
		preparedHTTPError(w, errPreparedAdmissionUncertain)
		return
	}
	if r.URL.Path == preparedCandidatesPath {
		fields, ok := deploymentFields(w, r, "stack", "stageId", "manifestSha256", "selectionDigest", "priorRequestId")
		if !ok || !validDeployStack(fields["stack"]) || !validApplyID(fields["stageId"]) || !preflight.ValidDigest("sha256:"+fields["manifestSha256"]) || !preflight.ValidDigest(fields["selectionDigest"]) || !validApplyID(fields["priorRequestId"]) {
			http.Error(w, "invalid prepared review request", http.StatusBadRequest)
			return
		}
		review, err := h.prepared.prepare(r.Context(), h, r.Header.Get(journalHeader), fields["stack"], fields["stageId"], fields["manifestSha256"], fields["selectionDigest"], fields["priorRequestId"])
		if err != nil {
			preparedHTTPError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
		return
	}
	fields, ok := deploymentFields(w, r, "candidateDigest", "requestId", "confirm")
	if !ok || !preflight.ValidDigest(fields["candidateDigest"]) || !validApplyID(fields["requestId"]) || fields["confirm"] != "apply-reviewed-candidate" {
		http.Error(w, "invalid prepared apply confirmation", http.StatusBadRequest)
		return
	}
	status, err := h.prepared.run(r.Context(), h, fields["candidateDigest"], fields["requestId"])
	if err != nil {
		preparedHTTPError(w, err)
		return
	}
	writeDeploymentStatus(w, status)
}

func preparedHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errPreparedAdmissionUncertain):
		http.Error(w, "prepared operation status unavailable; reconcile the original request", http.StatusServiceUnavailable)
	case errors.Is(err, prepared.ErrStore):
		http.Error(w, "prepared candidate storage unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, errHistoryCapacity):
		w.Header().Set(journalCapacityHeader, "low")
		http.Error(w, "deployment journal capacity reached", http.StatusInsufficientStorage)
	case errors.Is(err, prepared.ErrCapacity):
		http.Error(w, "prepared candidate capacity reached", http.StatusInsufficientStorage)
	default:
		http.Error(w, "prepared operation not eligible; check original request status", http.StatusConflict)
	}
}
