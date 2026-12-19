package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
)

func TestPullRefusedIsTheEnginesAnswerNotATransportFailure(t *testing.T) {
	for name, want := range map[string]struct {
		err     error
		refused bool
	}{
		"unauthorized":      {fmt.Errorf("x: %w", cerrdefs.ErrUnauthenticated), true},
		"forbidden":         {fmt.Errorf("x: %w", cerrdefs.ErrPermissionDenied), true},
		"bad request":       {fmt.Errorf("x: %w", cerrdefs.ErrInvalidArgument), true},
		"kept sentinel":     {fmt.Errorf("x: %w", ErrPullRefused), true},
		"not found":         {cerrdefs.ErrNotFound, false},
		"internal":          {cerrdefs.ErrInternal, false},
		"unavailable":       {cerrdefs.ErrUnavailable, false},
		"deadline":          {context.DeadlineExceeded, false},
		"connection failed": {errors.New("Cannot connect to the Docker daemon"), false},
		"flattened":         {errRegistryPull, false},
	} {
		if got := PullRefused(want.err); got != want.refused {
			t.Errorf("%s: %v, want %v", name, got, want.refused)
		}
	}
}
