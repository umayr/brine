package webhooks

import "context"

// The loops come back on their own only while the webhooks are on and there is
// something to come back for. Otherwise each waits for Wake, or for a write.

// changes is closed at the next write or Wake. A loop asks for it before it
// looks whether to wait, so that nothing is missed.
func (s *database) changes() <-chan struct{} {
	s.changing.Lock()
	defer s.changing.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

// Wake has the loops look again, as after Config.On changed.
func (s *database) Wake() {
	s.changing.Lock()
	defer s.changing.Unlock()
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *database) on() bool { return s.cfg.On == nil || s.cfg.On() }

// resting reports that nothing is set up that could send or run anything, and
// that nothing is under way. What cannot be read is not rest.
func (s *database) resting(ctx context.Context) bool {
	n, e := count(ctx, s.db, `SELECT EXISTS(SELECT 1 FROM endpoints)+EXISTS(SELECT 1 FROM triggers)+EXISTS(SELECT 1 FROM alert_destinations)
 +EXISTS(SELECT 1 FROM incoming_requests WHERE status IN ('accepted','running','unknown'))
 +EXISTS(SELECT 1 FROM waiting_events)
 +EXISTS(SELECT 1 FROM metadata_mutations WHERE state NOT IN ('published','aborted'))
 +EXISTS(SELECT 1 FROM lifecycle_records WHERE accepted_sent=0 OR (started>0 AND started_sent=0) OR (terminal IS NOT NULL AND terminal_sent=0))`)
	return e == nil && n == 0
}

// awaitOn returns once the webhooks are on, and false once ctx ends.
func (s *database) awaitOn(ctx context.Context) bool {
	for ctx.Err() == nil {
		changed := s.changes()
		if s.on() {
			return true
		}
		select {
		case <-ctx.Done():
		case <-changed:
		}
	}
	return false
}

// sampleLater is what the sampler waits on instead of the clock, or nil while
// it has something to sample for.
func (s *Service) sampleLater(ctx context.Context) <-chan struct{} {
	changed := s.changes()
	if !s.on() || s.cfg.Watch != nil && !s.cfg.Watch() && s.resting(ctx) {
		return changed
	}
	return nil
}
