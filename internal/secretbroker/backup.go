package secretbroker

import "context"

// BackupTo writes a consistent online copy of the reference store.
func (s *Store) BackupTo(ctx context.Context, destination string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if s.state.db == nil {
		return ErrUnavailable
	}
	if _, err := s.state.db.ExecContext(ctx, "VACUUM INTO ?", destination); err != nil {
		return ErrUnavailable
	}
	return nil
}
