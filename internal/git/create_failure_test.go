package git

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCreateFailureNamesACloneFailure(t *testing.T) {
	if got := CreateFailure(fmt.Errorf("git clone: %w", ErrClone)); !strings.HasPrefix(got, "Git could not clone the repository") {
		t.Fatalf("clone failure: %q", got)
	}
	for _, err := range []error{errors.New("stack exists"), context.DeadlineExceeded} {
		if got := CreateFailure(err); got != "Git stack creation failed; check the stack name before retrying" {
			t.Fatalf("%v: %q", err, got)
		}
	}
}
