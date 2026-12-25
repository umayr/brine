package webhooks

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"slices"
	"strings"
)

func knownEvent(id string) bool { return slices.Contains(Catalog, id) }

func validEndpoint(ep Endpoint) bool {
	if strings.TrimSpace(ep.Name) == "" || len(ep.Name) > 100 || len(ep.URL) > 2048 || ValidateDestination(ep.URL) != nil || len(ep.Events) == 0 || len(ep.Events) > len(Catalog) || len(ep.Stacks) > 100 {
		return false
	}
	seen := map[string]bool{}
	for _, event := range ep.Events {
		if !knownEvent(event) || seen[event] {
			return false
		}
		seen[event] = true
	}
	for _, stack := range ep.Stacks {
		if stack == "" || len(stack) > 128 {
			return false
		}
	}
	return true
}

func newSecret() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// SaveEndpoint returns a signing key only on creation. URL changes cancel old
// queued deliveries; they can never leak historical payloads to a new receiver.
func (s *outbox) SaveEndpoint(ctx context.Context, ep Endpoint) (Endpoint, string, error) {
	if ep.Stacks == nil {
		ep.Stacks = []string{}
	}
	if !validEndpoint(ep) {
		return Endpoint{}, "", ErrInvalid
	}
	secret := ""
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		var sealed []byte
		if ep.ID == "" {
			if ep.Version != 0 {
				return ErrConflict
			}
			if n, e := count(ctx, tx, "SELECT COUNT(*) FROM endpoints"); e != nil || n >= 100 {
				return cmp.Or(e, ErrCapacity)
			}
			ep.ID, ep.Version, ep.CreatedAt = newID("wh_"), 1, now
			secret = newSecret()
			sealed = s.seal([]byte(secret))
		} else {
			old, key, e := endpoint(ctx, tx, ep.ID)
			if e != nil {
				return e
			}
			if ep.Version != old.Version {
				return ErrConflict
			}
			sealed = key
			ep.Version++
			ep.CreatedAt = old.CreatedAt
			if old.URL != ep.URL {
				secret = newSecret()
				sealed = s.seal([]byte(secret))
				if e := s.cancelDeliveries(ctx, tx, ep.ID, "destination_changed"); e != nil {
					return e
				}
			}
		}
		ep.UpdatedAt = now
		return write(ctx, tx, "INSERT INTO endpoints(id,config,secret) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,secret=excluded.secret", ep.ID, marshal(ep), sealed)
	})
	if e != nil {
		return Endpoint{}, "", e
	}
	return ep, secret, nil
}

// endpoint is an endpoint and its sealed signing key.
func endpoint(ctx context.Context, q querier, id string) (ep Endpoint, sealed []byte, e error) {
	e = one(ctx, q, "SELECT config,secret FROM endpoints WHERE id=?", id).into(jsonColumn{&ep}, &sealed)
	return ep, sealed, e
}

// cancelDeliveries ends what is queued for an endpoint. What is being sent may
// finish.
func (s *outbox) cancelDeliveries(ctx context.Context, tx *sql.Tx, endpoint, why string) error {
	return write(ctx, tx, "UPDATE deliveries SET status='cancelled',error_category=?,updated=? WHERE endpoint_id=? AND status='pending'", why, encodeTime(s.now()), endpoint)
}

func (s *outbox) DeleteEndpoint(ctx context.Context, id string, version int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		ep, _, e := endpoint(ctx, tx, id)
		if e != nil {
			return e
		}
		if ep.Version != version {
			return ErrConflict
		}
		if e := s.cancelDeliveries(ctx, tx, id, "endpoint_deleted"); e != nil {
			return e
		}
		return write(ctx, tx, "DELETE FROM endpoints WHERE id=?", id)
	})
}

// RotateSecret retires what is queued with the old key too, so that no old key
// has to be kept.
func (s *outbox) RotateSecret(ctx context.Context, id string, version int64) (string, error) {
	secret := newSecret()
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		ep, _, e := endpoint(ctx, tx, id)
		if e != nil {
			return e
		}
		if ep.Version != version {
			return ErrConflict
		}
		ep.Version++
		ep.UpdatedAt = s.now()
		if e := write(ctx, tx, "UPDATE endpoints SET config=?,secret=? WHERE id=?", marshal(ep), s.seal([]byte(secret)), id); e != nil {
			return e
		}
		return s.cancelDeliveries(ctx, tx, id, "secret_rotated")
	})
	if e != nil {
		return "", e
	}
	return secret, nil
}

func (s *outbox) Endpoints(ctx context.Context) ([]Endpoint, error) {
	return records[Endpoint](ctx, s.db, "SELECT config FROM endpoints ORDER BY id LIMIT 100")
}
