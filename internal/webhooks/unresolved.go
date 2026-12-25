package webhooks

import (
	"context"
)

// UnresolvedRequests pages every blocking record, including retired triggers.
// Stable identity ordering avoids offset skips when a prior page is inspected.
// New records behind the cursor appear on refresh; this is not a frozen snapshot.
func (s *requests) UnresolvedRequests(ctx context.Context, cursor string) ([]IncomingRequest, string, error) {
	if cursor != "" && !validID(cursor) {
		return nil, "", ErrInvalid
	}
	out, err := records[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND id>? ORDER BY id LIMIT 201", cursor)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > 200 {
		out = out[:200]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}
