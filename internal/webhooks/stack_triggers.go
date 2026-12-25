package webhooks

import (
	"context"
)

// DeleteStackTriggers deletes every schedule and trigger of a stack, and
// cancels what they had queued, and forgets the updates its rule held back and
// its reliability settings and tries.
func (s *Service) DeleteStackTriggers(ctx context.Context, stackID string) error {
	triggers, err := s.Triggers(ctx)
	if err != nil {
		return err
	}
	for _, t := range triggers {
		if stackID != "" && t.StackID == stackID {
			if err := s.DeleteTrigger(ctx, t.ID, t.Version); err != nil {
				return err
			}
		}
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM update_holds WHERE stack_id=?", stackID); err != nil {
		return storage(err)
	}
	return s.forgetReliability(ctx, stackID)
}
