package metricshistory

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// MaxAgeDays bounds how old a clear may reach, in days.
const MaxAgeDays = 3650

// BadScope is a clear the history cannot honour: an age out of range, or a
// host it has no samples for. The caller asked for it wrong; it is not a failure.
type BadScope string

func (b BadScope) Error() string { return string(b) }

// Cutoff checks a clear's host and age, and returns the time before which it
// deletes. An empty host means every host. A host with no samples in the file
// is refused, so a clear is never reported as done for a host it cannot find.
func Cutoff(ctx context.Context, h History, host string, days int, now time.Time) (time.Time, error) {
	if days < 1 || days > MaxAgeDays {
		return time.Time{}, BadScope(fmt.Sprintf("The age must be 1 to %d days.", MaxAgeDays))
	}
	if host != "" {
		known, err := h.Hosts(ctx)
		if err != nil {
			return time.Time{}, err
		}
		if !slices.Contains(known, host) {
			return time.Time{}, BadScope("No metrics history is recorded for that host.")
		}
	}
	return now.UTC().AddDate(0, 0, -days), nil
}
