package deploys

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// A journal has one fixed word, and the API's caller what it is about.
func TestReasons(t *testing.T) {
	t.Parallel()
	var s *Service
	for _, tc := range []struct {
		err          error
		word, inFull string
	}{
		{&hostdeploy.TakeOverError{Volumes: []string{"a", "b"}}, "take_over_needs_review",
			"take_over_needs_review: existing volumes a, b"},
		{&hostdeploy.TakeOverError{Unknown: true}, "take_over_needs_review",
			"take_over_needs_review: volumes unknown"},
		{&PullError{Image: "example.com/a:1", Login: true, Registry: "example.com"}, "deploy_refused",
			"pull_login_required: example.com/a:1 (example.com refused it, and no saved login was used)"},
		{&PullError{Image: "example.com/a:1", Login: true, Registry: "example.com", Saved: true}, "deploy_refused",
			"pull_login_required: example.com/a:1 (example.com refused the saved login, or it has no access to this image)"},
		{hostdeploy.ErrHostBusy, "host_busy", "host_busy: the host is busy with other uploads; try again"},
		{hostdeploy.ErrNotReady, "host_not_ready", "host_not_ready: try again"},
		{hosts.ErrChecking, "host_unavailable", "host_not_ready: try again"},
		{hostdeploy.ErrOwnerOnly, "deploy_refused", "owner_only"},
		{hostdeploy.ErrReviewReplaced, "review_replaced", "review_replaced"},
		// A lock that stayed busy is not reported as a failed pull.
		{ErrGitBusy, "stack_busy", "stack_busy"},
		{ErrGitPull, "git_pull_failed", "git_pull_failed"},
		{errors.New("x"), "deploy_refused", "deploy_refused"},
	} {
		err := fmt.Errorf("plan: %w", tc.err)
		if got := s.Reason(err); got != tc.word {
			t.Errorf("%v: %q, want %q", err, got, tc.word)
		}
		if got := s.ReasonInFull(context.Background(), err); got != tc.inFull {
			t.Errorf("%v in full: %q, want %q", err, got, tc.inFull)
		}
	}
}

// A host that is busy for a moment is not told to change its access.
func TestMoveTellsAHostNotReadyFromOneWithoutAccess(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]string{
		hostdeploy.ErrNotReady:      "host_unavailable",
		hostdeploy.ErrNotDeployable: "no_deploy_access",
		hosts.ErrNotConnected:       "host_unavailable",
		hosts.ErrNotFound:           "host_gone",
	} {
		if got := moveHostReason(err); got == nil || got.Code != want {
			t.Errorf("%v: %+v, want %s", err, got, want)
		}
	}
	if got := moveHostReason(nil); got != nil {
		t.Errorf("a host that can deploy: %+v", got)
	}
}
