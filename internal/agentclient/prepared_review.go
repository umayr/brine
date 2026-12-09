package agentclient

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/distribution/reference"
)

const (
	preparedReviewSchema      = "dill.prepared-update/1"
	preparedReviewLimit       = 32 << 10
	preparedReviewMaxLifetime = 15 * time.Minute
	preparedReviewMaxActions  = 32
)

var preparedName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// PreparedReview contains the agent's display-only summary, not approval or
// executable instructions. Callers must persist and compare their own approval.
type PreparedReview struct {
	Schema          string                 `json:"schema"`
	CandidateDigest string                 `json:"candidateDigest"`
	TargetDigest    string                 `json:"targetDigest"`
	JournalID       string                 `json:"journalId"`
	Stack           string                 `json:"stack"`
	PriorRequestID  string                 `json:"priorRequestId"`
	ExpiresAt       time.Time              `json:"expiresAt"`
	Actions         []PreparedReviewAction `json:"actions"`
}

type PreparedReviewAction struct {
	Service string `json:"service"`
	Action  string `json:"action"`
	Image   string `json:"image"`
}

func preparedDigest(s string) bool {
	digest, ok := strings.CutPrefix(s, "sha256:")
	return ok && canonicalHex(digest, 32)
}

func preparedImageReference(s string) bool {
	if len(s) > 384 {
		return false
	}
	named, err := reference.ParseNormalizedNamed(s)
	if err != nil || named.String() != s {
		return false
	}
	digested, ok := named.(reference.Digested)
	_, tagged := named.(reference.Tagged)
	return ok && !tagged && preparedDigest(digested.Digest().String())
}

func (r PreparedReview) valid(now time.Time) bool {
	if r.Schema != preparedReviewSchema || !preparedDigest(r.CandidateDigest) || !preparedDigest(r.TargetDigest) || !canonicalHex(r.JournalID, 16) || !canonicalHex(r.PriorRequestID, 16) ||
		len(r.Stack) > 128 || !preparedName.MatchString(r.Stack) || now.IsZero() || !now.Before(r.ExpiresAt) || r.ExpiresAt.After(now.Add(preparedReviewMaxLifetime)) || len(r.Actions) == 0 || len(r.Actions) > preparedReviewMaxActions {
		return false
	}
	previous := ""
	for _, a := range r.Actions {
		if !preparedName.MatchString(a.Service) || a.Service <= previous || a.Action != "recreate" || !preparedImageReference(a.Image) {
			return false
		}
		previous = a.Service
	}
	return true
}

func exactPreparedObject(b []byte, keys ...string) (map[string]json.RawMessage, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(b, &object) != nil || len(object) != len(keys) {
		return nil, false
	}
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			return nil, false
		}
	}
	return object, true
}

func decodePreparedReview(b []byte, target, journal, stack, prior string, now time.Time) (PreparedReview, error) {
	if len(b) == 0 || len(b) > preparedReviewLimit || checkJSON(b) != nil {
		return PreparedReview{}, ErrProtocol
	}
	object, ok := exactPreparedObject(b, "schema", "candidateDigest", "targetDigest", "journalId", "stack", "priorRequestId", "expiresAt", "actions")
	if !ok {
		return PreparedReview{}, ErrProtocol
	}
	var actions []json.RawMessage
	if json.Unmarshal(object["actions"], &actions) != nil || len(actions) == 0 || len(actions) > preparedReviewMaxActions {
		return PreparedReview{}, ErrProtocol
	}
	for _, action := range actions {
		if _, ok := exactPreparedObject(action, "service", "action", "image"); !ok {
			return PreparedReview{}, ErrProtocol
		}
	}
	var result PreparedReview
	if json.Unmarshal(b, &result) != nil || !result.valid(now) || result.TargetDigest != target || result.JournalID != journal || result.Stack != stack || result.PriorRequestID != prior {
		return PreparedReview{}, ErrProtocol
	}
	return result, nil
}
