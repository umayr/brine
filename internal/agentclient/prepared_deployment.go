package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

const (
	preparedCandidatesPath = "/v1/deploy/candidates"
	preparedApplyPath      = "/v1/deploy/candidate-apply"
)

// PreparedSelection binds preparation to an already-inspected qualified
// preview and exact managed journal head. It is not approval to execute.
type PreparedSelection struct {
	StageID, ManifestSHA256, Stack, SelectionDigest, PriorRequestID string
	JournalID, TargetDigest                                         string
}

func (c *Client) PrepareCandidate(ctx context.Context, epoch string, selection PreparedSelection) (PreparedReview, error) {
	if c == nil || c.deployBearer == "" || ctx == nil || !canonicalHex(selection.StageID, 16) || !canonicalHex(selection.ManifestSHA256, 32) || !canonicalHex(selection.PriorRequestID, 16) || !canonicalHex(selection.JournalID, 16) ||
		len(selection.Stack) > 128 || !preparedName.MatchString(selection.Stack) || !preparedDigest(selection.SelectionDigest) || !preparedDigest(selection.TargetDigest) {
		return PreparedReview{}, ErrProtocol
	}
	session, err := c.httpsSession(epoch)
	if err != nil {
		return PreparedReview{}, ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	stop := context.AfterFunc(session, cancel)
	defer stop()
	body, err := json.Marshal(map[string]string{"stack": selection.Stack, "stageId": selection.StageID, "manifestSha256": selection.ManifestSHA256, "selectionDigest": selection.SelectionDigest, "priorRequestId": selection.PriorRequestID})
	if err != nil {
		return PreparedReview{}, ErrProtocol
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+preparedCandidatesPath, bytes.NewReader(body))
	if err != nil {
		return PreparedReview{}, ErrProtocol
	}
	req.GetBody = nil
	req.Header.Set(journalHeader, selection.JournalID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return PreparedReview{}, ErrProtocol
	}
	defer resp.Body.Close()
	journals := resp.Header.Values(journalHeader)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || len(journals) != 1 || journals[0] != selection.JournalID {
		return PreparedReview{}, ErrProtocol
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, preparedReviewLimit+1))
	if err != nil || ctx.Err() != nil || session.Err() != nil {
		return PreparedReview{}, ErrProtocol
	}
	return decodePreparedReview(raw, selection.TargetDigest, selection.JournalID, selection.Stack, selection.PriorRequestID, time.Now())
}

// ApplyPreparedCandidate submits an already approved target-owned candidate
// once. The caller must bind its approval and persist requestID first. On an
// uncertain result, use JournalDeploymentStatus with that exact requestID;
// never retry with a new request or fall back to ordinary apply.
func (c *Client) ApplyPreparedCandidate(ctx context.Context, epoch string, review PreparedReview, requestID string) (DeploymentStatus, error) {
	if c == nil || c.deployBearer == "" || !canonicalHex(requestID, 16) || !review.valid(time.Now()) {
		return DeploymentStatus{}, ErrProtocol
	}
	body, err := json.Marshal(map[string]string{"candidateDigest": review.CandidateDigest, "requestId": requestID, "confirm": "apply-reviewed-candidate"})
	if err != nil {
		return DeploymentStatus{}, ErrProtocol
	}
	return c.deploymentStatus(ctx, epoch, requestID, review.Stack, preparedApplyPath, review.JournalID, body)
}
