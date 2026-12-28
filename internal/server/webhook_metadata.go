package server

import (
	"context"
	"log"
	"time"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func observeMetadata(stacks *store.FSStore) webhooks.MetadataObservationFunc {
	return func(ctx context.Context, id string) (webhooks.MetadataObservation, error) {
		if ctx.Err() != nil {
			return webhooks.MetadataObservation{}, ctx.Err()
		}
		st, exists, e := stacks.ObserveMetadata(store.StackID(id))
		if e != nil {
			return webhooks.MetadataObservation{}, webhooks.ErrInvalid
		}
		if !exists {
			return webhooks.MetadataObservation{Exists: false}, nil
		}
		return webhooks.MetadataObservation{Exists: true, StackID: webhookStackID(st), Head: st.EventHead}, nil
	}
}

// journalMetadata has every change of a stack told to the webhooks while they
// are on.
func journalMetadata(ctx context.Context, stacks *store.FSStore, svc *webhooks.Service, on func() bool) error {
	if on() {
		if e := svc.ReconcileMetadata(ctx); e != nil {
			return e
		}
	}
	stacks.SetMetadataObserver(func(change store.MetadataChange) (store.MetadataCommit, error) {
		if !on() {
			return store.MetadataCommit{}, nil
		}
		st := change.After
		if st == nil {
			st = change.Before
		}
		if st == nil {
			return store.MetadataCommit{}, webhooks.ErrInvalid
		}
		sid := webhookStackID(st)
		if sid == "" {
			return store.MetadataCommit{}, webhooks.ErrInvalid
		}
		beforeHead := ""
		if change.Before != nil {
			beforeHead = change.Before.EventHead
		}
		source := "workspace"
		if st.Git != nil {
			source = "git"
		}
		base := webhooks.Event{Stack: webhooks.Resource{ID: sid, Name: st.Name, Kind: "stack"}, Source: webhooks.Resource{Kind: source}, Target: webhooks.Resource{Kind: "none"}, Outcome: "success"}
		event := base
		event.Type = "stack.updated"
		if change.Before == nil {
			event.Type = "stack.created"
		}
		if change.After == nil {
			event.Type = "stack.deleted"
		}
		prepareCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		id, e := svc.BeginMetadataMutation(prepareCtx, string(st.ID), sid, beforeHead, change.Kind, []webhooks.Event{event})
		if e != nil {
			return store.MetadataCommit{}, e
		}
		return store.MetadataCommit{ID: id, Done: func(commitErr error) {
			if commitErr != nil {
				return
			}
			saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if e := svc.ConfirmMetadataMutation(saveCtx, id, sid); e != nil {
				log.Print("Webhook source metadata confirmation deferred; durable commit marker will be reconciled")
			}
		}}, nil
	})
	return nil
}
