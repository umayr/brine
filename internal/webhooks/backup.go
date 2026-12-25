package webhooks

import (
	"context"
)

// BackupTo writes a consistent online copy of the database. It runs on the
// service's single connection, so it is ordered with every write.
func (s *database) BackupTo(ctx context.Context, destination string) error {
	return write(ctx, s.db, "VACUUM INTO ?", destination)
}
