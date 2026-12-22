package prepared

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
)

const RecordVersion = "dill.prepared-update/1"
const MaxRecordBytes = 64 << 10
const MaxLifetime = 15 * time.Minute

var ErrRecord = errors.New("prepared update record invalid or unavailable")

// Record is private target-local candidate material. Encoding it is not
// admission, and decoding it is not proof of live ownership or current policy.
// The eventual store and locked executor must make those comparisons separately.
type Record struct {
	Version         string      `json:"version"`
	JournalID       string      `json:"journalId"`
	PriorRequestID  string      `json:"priorRequestId"`
	StageID         string      `json:"stageId"`
	ManifestDigest  string      `json:"manifestDigest"`
	ToolchainDigest string      `json:"toolchainDigest"`
	PolicyDigest    string      `json:"policyDigest"`
	IssuedAt        time.Time   `json:"issuedAt"`
	ExpiresAt       time.Time   `json:"expiresAt"`
	Update          BoundUpdate `json:"update"`
}

// EncodeRecord validates the typed update then returns canonical file bytes
// and the domain-separated digest of those exact bytes. It does not persist.
func EncodeRecord(r Record) ([]byte, string, error) {
	if !r.valid() {
		return nil, "", ErrRecord
	}
	r.IssuedAt, r.ExpiresAt = r.IssuedAt.UTC(), r.ExpiresAt.UTC()
	// Canonical order is verified rather than silently reordering actions.
	body, err := json.Marshal(r)
	if err != nil || len(body) > MaxRecordBytes {
		return nil, "", ErrRecord
	}
	return body, operation.Digest(RecordVersion + "\x00" + string(body)), nil
}

// DecodeRecord checks an existing private record against the expected digest
// and time. Exact re-encoding rejects missing, duplicate, unknown and
// alternate spellings without expanding the accepted persisted format.
func DecodeRecord(body []byte, expected string, now time.Time) (Record, error) {
	if len(body) == 0 || len(body) > MaxRecordBytes || !preflight.ValidDigest(expected) || now.IsZero() ||
		operation.Digest(RecordVersion+"\x00"+string(body)) != expected {
		return Record{}, ErrRecord
	}
	var r Record
	if json.Unmarshal(body, &r) != nil || now.Before(r.IssuedAt) || !now.Before(r.ExpiresAt) {
		return Record{}, ErrRecord
	}
	canonical, _, err := EncodeRecord(r)
	if err != nil || !bytes.Equal(canonical, body) {
		return Record{}, ErrRecord
	}
	return r, nil
}

func (r Record) valid() bool {
	if r.Version != RecordVersion || !validRef(r.JournalID) || !validRef(r.PriorRequestID) || !validRef(r.StageID) ||
		!preflight.ValidDigest(r.ManifestDigest) || !preflight.ValidDigest(r.ToolchainDigest) || !preflight.ValidDigest(r.PolicyDigest) ||
		r.IssuedAt.IsZero() || r.ExpiresAt.IsZero() || !r.ExpiresAt.After(r.IssuedAt) || r.ExpiresAt.Sub(r.IssuedAt) > MaxLifetime {
		return false
	}
	return r.Update.valid()
}

func (u BoundUpdate) valid() bool {
	if !u.Target.Valid() || !preflight.ValidName(u.Stack) || len(u.Stack) > 128 || !preflight.ValidDigest(u.InputDigest) ||
		!preflight.ValidDigest(u.SelectionDigest) || !preflight.ValidID(u.NetworkID) || len(u.Replacements) == 0 || len(u.Replacements) > maxServices {
		return false
	}
	oldIDs := make(map[string]bool, len(u.Replacements))
	images := make(map[string]string, len(u.Replacements))
	last := ""
	for _, a := range u.Replacements {
		if a.Service <= last || !preflight.ValidName(a.Service) || !preflight.ValidName(a.ContainerName) || a.ContainerName != (&config.Service{}).EffectiveContainerName(u.Stack, a.Service) ||
			!preflight.ValidID(a.OldID) || a.OldID == u.NetworkID || oldIDs[a.OldID] || !canonicalDigestImage(a.Image) || !preflight.ValidDigest(a.ImageID) {
			return false
		}
		if previous := images[a.Image]; previous != "" && previous != a.ImageID {
			return false
		}
		last = a.Service
		oldIDs[a.OldID] = true
		images[a.Image] = a.ImageID
	}
	return true
}

func validRef(s string) bool {
	if len(s) != 32 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}
