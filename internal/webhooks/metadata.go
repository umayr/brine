package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const TargetRegistryScope = "registry:"

const metadataSchema = `CREATE TABLE IF NOT EXISTS metadata_mutations(id TEXT PRIMARY KEY,name TEXT NOT NULL,stack_id TEXT NOT NULL,before_head TEXT NOT NULL,kind TEXT NOT NULL,events BLOB NOT NULL,state TEXT NOT NULL,created INTEGER NOT NULL,updated INTEGER NOT NULL);CREATE INDEX IF NOT EXISTS metadata_pending ON metadata_mutations(state,created);`

type MetadataObservation struct {
	Exists        bool
	StackID, Head string
}
type MetadataObservationFunc func(context.Context, string) (MetadataObservation, error)

func (s *Service) ConfigureMetadataObservation(observe MetadataObservationFunc) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.running.Load() || s.closed {
		return ErrConflict
	}
	s.metadataObserve = observe
	return nil
}

// BeginMetadataMutation journals sanitized intent before the metadata commit.
// The previous metadata head proves its predecessor committed, closing the
// callback/crash window before another mutation can replace that evidence.
func (s *Service) BeginMetadataMutation(ctx context.Context, name, stackID, beforeHead, kind string, events []Event) (string, error) {
	if !validID(name) || !validID(stackID) || (beforeHead != "" && !validID(beforeHead)) || !slices.Contains([]string{"write", "delete", "registry"}, kind) || len(events) == 0 || len(events) > 8 {
		return "", ErrInvalid
	}
	id, now := newID("meta_"), s.now()
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		if beforeHead != "" {
			if e := s.confirmMetadata(ctx, tx, beforeHead, stackID, true); e != nil && !errors.Is(e, ErrNotFound) {
				return e
			}
		}
		if n, e := count(ctx, tx, "SELECT COUNT(*) FROM metadata_mutations WHERE name=? AND state='prepared'", name); e != nil || n > 0 {
			return cmp.Or(e, ErrConflict)
		}
		if e := metadataRoom(ctx, tx, 1); e != nil {
			return e
		}
		for i := range events {
			events[i].ID, events[i].SchemaVersion, events[i].OccurredAt = fmt.Sprintf("%s:%d", id, i), 1, now
			if !mutationEvent(events[i], name, stackID, kind) || !validEvent(events[i]) {
				return ErrInvalid
			}
		}
		return write(ctx, tx, "INSERT INTO metadata_mutations(id,name,stack_id,before_head,kind,events,state,created,updated) VALUES(?,?,?,?,?,?,'prepared',?,?)", id, name, stackID, beforeHead, kind, marshal(events), encodeTime(now), encodeTime(now))
	})
	if e != nil {
		return "", e
	}
	return id, nil
}

// mutationEvent reports whether event is about what the mutation changes.
func mutationEvent(event Event, name, stackID, kind string) bool {
	if kind == "registry" {
		return strings.HasPrefix(name, TargetRegistryScope) && len(name) == len(TargetRegistryScope)+64 && stackID == name && event.Stack.ID == "" && validID(event.Target.ID) && slices.Contains([]string{"target.enrolled", "target.updated", "target.removed"}, event.Type)
	}
	return event.Stack.ID == stackID && (event.Stack.Name == "" || event.Stack.Name == name)
}

// metadataRoom removes what is published or aborted, whose events are in the
// outbox and which proves nothing any more, and says whether n more fit.
func metadataRoom(ctx context.Context, tx *sql.Tx, n int) error {
	if e := write(ctx, tx, "DELETE FROM metadata_mutations WHERE state IN ('published','aborted')"); e != nil {
		return e
	}
	if kept, e := count(ctx, tx, "SELECT COUNT(*) FROM metadata_mutations"); e != nil || kept+n > 100000 {
		return cmp.Or(e, ErrCapacity)
	}
	return nil
}

func (s *Service) confirmMetadata(ctx context.Context, tx *sql.Tx, id, stackID string, recovered bool) error {
	var stored []byte
	var state string
	if e := one(ctx, tx, "SELECT events,state FROM metadata_mutations WHERE id=? AND stack_id=?", id, stackID).into(&stored, &state); e != nil {
		return e
	}
	switch state {
	case "committed", "published":
		return nil
	case "prepared":
	default:
		return ErrConflict
	}
	var events []Event
	if json.Unmarshal(stored, &events) != nil {
		return storage(errDamaged)
	}
	now := s.now()
	for i := range events {
		events[i].OccurredAt = now
		if recovered {
			events[i].Reconciled = true
			events[i].Reason = cmp.Or(events[i].Reason, "reconciled_metadata_commit")
		}
	}
	return write(ctx, tx, "UPDATE metadata_mutations SET state='committed',events=?,updated=? WHERE id=?", marshal(events), encodeTime(now), id)
}

func (s *Service) ConfirmMetadataMutation(ctx context.Context, id, stackID string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return s.confirmMetadata(ctx, tx, id, stackID, false) })
}

// ReconcileMetadata never treats unreadable metadata as deletion or success.
func (s *Service) ReconcileMetadata(ctx context.Context) error {
	if s.metadataObserve != nil {
		if e := s.reconcilePrepared(ctx); e != nil {
			return e
		}
	}
	type committed struct {
		id     string
		events []Event
	}
	ready, e := all(ctx, s.db, func(r *committed) []any { return []any{&r.id, jsonColumn{&r.events}} }, "SELECT id,events FROM metadata_mutations WHERE state='committed' ORDER BY created LIMIT 100")
	if e != nil {
		return e
	}
	for _, r := range ready {
		for _, event := range r.events {
			if e := s.Publish(ctx, event); e != nil {
				return e
			}
		}
		if e := write(ctx, s.db, "UPDATE metadata_mutations SET state='published' WHERE id=? AND state='committed'", r.id); e != nil {
			return e
		}
	}
	return nil
}

// reconcilePrepared asks the metadata what became of the mutations nobody
// confirmed. It asks outside any transaction, avoiding store/DB inversion.
func (s *Service) reconcilePrepared(ctx context.Context) error {
	type record struct{ id, name, stackID, before, kind string }
	batch, e := all(ctx, s.db, func(r *record) []any { return []any{&r.id, &r.name, &r.stackID, &r.before, &r.kind} }, "SELECT id,name,stack_id,before_head,kind FROM metadata_mutations WHERE state='prepared' ORDER BY updated,id LIMIT 100")
	if e != nil {
		return e
	}
	for _, r := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		seen, unread := s.metadataObserve(ctx, r.name)
		at := func(head string) bool { return seen.Exists && seen.StackID == r.stackID && seen.Head == head }
		committed, aborted := at(r.id), !seen.Exists || at(r.before)
		if r.kind == "delete" {
			committed, aborted = !seen.Exists, at(r.before)
		}
		if unread == nil && committed {
			if e := s.inTx(ctx, func(tx *sql.Tx) error { return s.confirmMetadata(ctx, tx, r.id, r.stackID, true) }); e != nil && !errors.Is(e, ErrConflict) {
				return e
			}
			continue
		}
		state := "prepared" // asked again after the others
		if unread == nil && aborted {
			state = "aborted"
		}
		if e := write(ctx, s.db, "UPDATE metadata_mutations SET state=?,updated=? WHERE id=? AND state='prepared'", state, encodeTime(s.now()), r.id); e != nil {
			return e
		}
	}
	return nil
}
