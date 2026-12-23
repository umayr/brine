package webhooks

import "context"

// DeleteStackTriggers deletes every schedule and trigger of a stack, and
// cancels what they had queued.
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
	return nil
}
