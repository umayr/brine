package webhooks

import (
	"context"
)

// BackupTo writes a consistent online copy of the database. It runs on the
// service's single connection, so it is ordered with every write.
func (s *Service) BackupTo(ctx context.Context, destination string) error {
	_, err := s.db.ExecContext(ctx, "VACUUM INTO ?", destination)
	return storage(err)
}
