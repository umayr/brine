package backup

import "context"

// Take is one snapshot without the retention and the history of a Run.
func Take(ctx context.Context, destination string, src Source) (string, error) {
	destination, lock, err := openDestination(destination, src)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	return take(ctx, destination, src)
}
