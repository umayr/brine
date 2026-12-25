package deploys

import (
	"context"
	"errors"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// reasons are the fixed words for why nothing was sent: the first that fits the
// error is said. Those with api set are for a caller of the API, who can act on
// them; journals, logs and alerts say deploy_refused.
var reasons = []struct {
	word string
	fits func(error) bool
	api  bool
}{
	{"git_sign_in_failed", is(git.ErrSignIn), false},
	{"git_history_rewritten", is(git.ErrDiverged), false},
	{"git_branch_changed", is(git.ErrBranchChanged), false},
	{"git_branch_missing", is(git.ErrNoBranch), false},
	{"git_pull_failed", is(ErrGitPull), false},
	{"stack_busy", is(ErrGitBusy), false},
	{"revision_unavailable", is(ErrGitRevision), false},
	{"auto_deploy_off", is(ErrAutoDeployOff), false},

	{"owner_only", is(hostdeploy.ErrOwnerOnly), true},
	{"take_over_not_needed", is(hostdeploy.ErrNoTakeOver), true},
	{"registry_credentials_unused", is(ErrRegistryLogin), true},
	{"no_such_snapshot", is(hostdeploy.ErrSnapshotGone), true},
	{"unrecorded_snapshot_not_confirmed", is(hostdeploy.ErrUnrecordedSnapshot), true},
	{"restore_unsupported", is(hostdeploy.ErrRestoreUnsupported, hostdeploy.ErrSnapshotsUnsupported), true},
	{"snapshot_removal_unsupported", is(hostdeploy.ErrRemovalUnsupported), true},
	{"project_images_unavailable", is(hostdeploy.ErrNoImages, hostdeploy.ErrImageName), true},
	{"auto_deploy_not_paused", is(ErrPauseAutoDeploy), true},
	{"files_changed", is(hostdeploy.ErrFilesChanged), true},
	{"bindings_changed", is(hostdeploy.ErrBindingsChanged), true},
	{"review_replaced", is(hostdeploy.ErrNotFound, hostdeploy.ErrNotReviewed), true},
	{"restore_may_still_be_writing", is(ErrMayBeWriting), true},

	{"waiting_for_approval", is(hostdeploy.ErrNeedsApproval), false},
	{"approval_turned_off", is(hostdeploy.ErrApprovalOff), false},
	{"backup_source_not_approved", is(hostdeploy.ErrBackupWaits), false},
	{"review_replaced", is(hostdeploy.ErrReviewReplaced), false},
	{"host_busy", is(hostdeploy.ErrHostBusy), false},
	{"source_unavailable", is(ErrSource), false},
	{"source_unavailable", as[*hostdeploy.SourceError], false},
	{"not_deployed_by_brine", is(hostdeploy.ErrNotDeployedByBrine), false},
	{"take_over_needs_review", is(hostdeploy.ErrNeedsTakeOver), false},
	{"broker_stack", is(hostdeploy.ErrTakeOverLabel), false},
	{"rollback_unsupported", is(hostdeploy.ErrRollbackRefused), false},
	{"plan_refused", as[*hostdeploy.Refused], false},
	{"secrets_unavailable", as[*secretfiles.Error], false},
	{"registry_logins_unreadable", is(registrylogin.ErrUnreadable), false},
	{"variables_unavailable", is(ErrVariables), false},
	{"engine_mismatch", is(ErrEngine), false},
	{"host_unavailable", is(hosts.ErrNotConnected), false},
	{"host_not_ready", is(hostdeploy.ErrNotReady), false},
	{"host_not_deployable", is(hostdeploy.ErrNotDeployable), false},
	{"action_unavailable", is(hostdeploy.ErrActionUnavailable), false},
	{"rollback_unsupported", is(hostdeploy.ErrRollbackUnsupported), false},
	{"nothing_to_recover", is(hostdeploy.ErrNothingToRecover), false},
	{"confirmation_mismatch", is(hostdeploy.ErrConfirmStack), false},
	{"deploy_state_unreadable", is(hostdeploy.ErrUnreadable), false},
	{"engine_changed", is(hostdeploy.ErrEngineChanged), false},
	{"admission_denied", is(store.ErrStackNotFound), false},
	{"host_unavailable", is(context.Canceled, context.DeadlineExceeded), false},
}

func is(targets ...error) func(error) bool {
	return func(err error) bool {
		for _, target := range targets {
			if errors.Is(err, target) {
				return true
			}
		}
		return false
	}
}

func as[T error](err error) bool { return errors.As(err, new(T)) }

// Reason names why nothing was sent, for journals, logs and alerts. It is always
// a fixed word: Git's and Dill's own text and the host's details stay out.
func (s *Service) Reason(err error) string { return s.reason(err, false) }

func (s *Service) reason(err error, api bool) string {
	var stop *RuleStop
	var blocked *hostdeploy.BlockedError
	var fallback *hostdeploy.FallbackError
	held, _ := hostdeploy.HeldReason(err)
	switch {
	case errors.As(err, &stop):
		return stop.Reason
	case errors.As(err, &blocked):
		// A request this process is still driving is busy, as a local stack is when
		// its lock is held. One left by an earlier process, like an unknown
		// outcome, needs someone to read its status.
		if s.Following(blocked.Record.Stack, blocked.Record.RequestID) {
			return "stack_busy"
		}
		return "unresolved_request"
	case held != "":
		return held
	case errors.As(err, &fallback) && fallback.Fallback != hostdeploy.FallbackSource:
		return string(fallback.Fallback)
	case errors.As(err, &fallback):
		return "source_unavailable"
	}
	for _, r := range reasons {
		if (api || !r.api) && r.fits(err) {
			return r.word
		}
	}
	return "deploy_refused"
}

// ReasonInFull is Reason for a caller of the API: where it helps, the word is
// followed by the images, volumes, services or secrets it is about, never by a
// value.
func (s *Service) ReasonInFull(err error) string {
	var (
		takeOver    *hostdeploy.TakeOverError
		login       *PlatformLoginError
		mixed       *PlatformNeverError
		pull        *PullError
		missing     *hostdeploy.GoBackError
		secret      *secretfiles.Error
		refusedHost *hosts.RefusedError
		refused     *hostdeploy.Refused
	)
	switch {
	case is(hostdeploy.ErrNotReady, hosts.ErrChecking)(err):
		return "host_not_ready: try again"
	case errors.Is(err, hostdeploy.ErrHostBusy):
		return "host_busy: " + hostdeploy.ErrHostBusy.Error()
	case errors.As(err, &takeOver) && len(takeOver.Volumes) > 0:
		reason := "take_over_needs_review: existing volumes " + strings.Join(takeOver.Volumes, ", ")
		if takeOver.Containers {
			reason += "; the host also has containers of this stack, which confirming takes over"
		}
		return reason
	case errors.As(err, &takeOver) && takeOver.Unknown:
		return "take_over_needs_review: volumes unknown"
	case errors.As(err, &login):
		return "platform_with_registry_login: " + login.Error()
	case errors.As(err, &mixed):
		return "platform_with_pull_never: " + mixed.Error()
	case errors.As(err, &pull):
		switch {
		case pull.Login:
			return "pull_login_required: " + pull.Image + " (" + pull.Refusal() + ")"
		case pull.Unknown:
			return "pull_unknown: " + pull.Image
		}
		return "pull_failed: " + pull.Image
	case errors.Is(err, hostdeploy.ErrImageMissing):
		return "image_unavailable: " + err.Error()
	case errors.As(err, &missing):
		return "cannot_go_back: " + missing.Missing
	case errors.As(err, &secret):
		if secret.Name == "" {
			return "secrets_unavailable: " + secret.Reason
		}
		return "secrets_unavailable: " + secret.Name + " (" + secret.Reason + ")"
	case errors.As(err, &refusedHost):
		return "host_refused: " + refusedHost.Reason
	case errors.As(err, &refused):
		// Those of Dill's refusals that say what to ask for next.
		switch refused.Reason() {
		case hostdeploy.ReasonDataUnknown:
			return refused.Refusal.GetReason() + unknownData(refused.Refusal.GetDataUnknown())
		case hostdeploy.ReasonUpdateInterrupted, hostdeploy.ReasonUnsupported:
			return refused.Refusal.GetReason()
		case "image_unavailable": // which of a go back's images are gone
			return refused.Refusal.GetReason() + ": " + refused.Refusal.GetDetail()
		}
		if refused.Upgrade != "" {
			return "plan_refused: " + refused.Upgrade
		}
	}
	return s.reason(err, true)
}

// unknownData names what a data_unknown refusal is over.
func unknownData(items []*agentapi.UnknownData) string {
	var out []string
	for _, u := range items {
		words := u.GetService()
		if u.GetRequestId() != "" {
			words += " restore request " + u.GetRequestId()
		}
		if u.GetSnapshotId() != "" {
			words += " snapshot " + u.GetSnapshotId()
		}
		out = append(out, words)
	}
	if len(out) == 0 {
		return ""
	}
	return ": " + strings.Join(out, "; ")
}
